package livedebt

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	StoreSQL = `INSERT INTO live_apply_debts
         (run_id, bot_id, baseline_rev, target_rev, runtime_model, runtime_effort, runtime_fast, created_at)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?)
         ON CONFLICT(run_id) DO NOTHING`
	SelectSQL = "SELECT * FROM live_apply_debts WHERE run_id = ?"
	CommitSQL = `UPDATE runs SET runtime_model = ?, runtime_effort = ?, runtime_fast = ?,
           live_rev = CASE WHEN launch_rev = ? OR launch_rev = ? THEN ? ELSE NULL END
         WHERE id = ? AND bot_id = ?`
	DeleteSQL  = "DELETE FROM live_apply_debts WHERE run_id = ?"
	RecoverSQL = "SELECT run_id FROM live_apply_debts UNION SELECT id FROM runs WHERE live_rev IS NOT NULL"

	firstRetry = 250 * time.Millisecond
	fastRetry  = 10 * time.Millisecond
	maxRetry   = 30 * time.Second
)

var ErrMissingDeps = errors.New("livedebt: missing deps")

type StatusEmitter interface {
	EmitBotStatus(ctx context.Context, bot ports.BotID)
}

type Deps struct {
	Store  *db.CoreStore
	Clock  ports.Clock
	Tasks  ports.BgTasks
	Status StatusEmitter
	Fast   bool
}

type Service struct {
	d       Deps
	mu      sync.Mutex
	memory  map[string]prompt.RuntimeDebt
	workers map[string]bool
	passes  map[string]chan struct{}

	afterRead func(runID string)
	onWait    func(runID string)
}

func New(d Deps) (*Service, error) {
	if missing(d.Store, d.Clock, d.Tasks, d.Status) {
		return nil, ErrMissingDeps
	}
	return &Service{d: d, memory: map[string]prompt.RuntimeDebt{}, workers: map[string]bool{}, passes: map[string]chan struct{}{}}, nil
}

func (s *Service) LaunchRev(bot db.Bot) string { return launchrev.Of(bot) }

func (s *Service) PersistAndCommit(ctx context.Context, debt prompt.RuntimeDebt) (string, bool) {
	if err := s.store(ctx, debt); err != nil {
		s.mu.Lock()
		s.memory[debt.RunID] = debt
		s.mu.Unlock()
		s.scheduleRetry(ctx, debt.RunID)
		return "live_runtime_debt_store_failed: " + err.Error(), false
	}
	if _, err := s.commit(ctx, debt.RunID); err != nil {
		s.scheduleRetry(ctx, debt.RunID)
		return "live_runtime_write_failed: " + err.Error(), false
	}
	if _, err := s.stamp(ctx, debt.RunID); err != nil {
		slog.Warn("live runtime was stored; launch revision stamp remains retryable", "run_id", debt.RunID, "error", err)
		s.scheduleRetry(ctx, debt.RunID)
	}
	return "", true
}

func (s *Service) store(ctx context.Context, d prompt.RuntimeDebt) error {
	return s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, StoreSQL, d.RunID, d.BotID, d.BaselineRev, d.TargetRev, d.RuntimeModel, d.RuntimeEffort, d.RuntimeFast, d.CreatedAt)
		return err
	})
}

func (s *Service) stamp(ctx context.Context, runID string) (stamped bool, err error) {
	err = s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		stamped, err = launchrev.StampLiveRevision(ctx, q, runID)
		return err
	})
	return stamped, err
}

func readDebt(ctx context.Context, q db.CoreConn, runID string) (*prompt.RuntimeDebt, error) {
	rows, err := q.QueryContext(ctx, SelectSQL, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var d prompt.RuntimeDebt
	if err := rows.Scan(db.StrictDests(&d.RunID, &d.BotID, &d.BaselineRev, &d.TargetRev, &d.RuntimeModel, &d.RuntimeEffort, &d.RuntimeFast, &d.CreatedAt)...); err != nil {
		return nil, err
	}
	return &d, rows.Err()
}

func (s *Service) commit(ctx context.Context, runID string) (*prompt.RuntimeDebt, error) {
	var out *prompt.RuntimeDebt
	gone := false
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		gone = false
		d, err := readDebt(ctx, q, runID)
		if err != nil || d == nil {
			return err
		}
		res, err := q.ExecContext(ctx, CommitSQL, d.RuntimeModel, d.RuntimeEffort, d.RuntimeFast, d.BaselineRev, d.TargetRev, d.TargetRev, d.RunID, d.BotID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			gone = true
			return sql.ErrNoRows
		}
		if _, err := q.ExecContext(ctx, DeleteSQL, d.RunID); err != nil {
			return err
		}
		out = d
		return nil
	})
	if gone {
		if derr := s.d.Store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, DeleteSQL, runID)
			return err
		}); derr != nil {
			slog.Warn("live-apply debt of a missing run not dropped", "run_id", runID, "error", derr)
		}
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) RetryOnce(ctx context.Context, run ports.RunID) error {
	_, err := s.Retry(ctx, string(run))
	return err
}

func (s *Service) beginPass(ctx context.Context, runID string) (func(), error) {
	for {
		s.mu.Lock()
		busy, running := s.passes[runID]
		if !running {
			done := make(chan struct{})
			s.passes[runID] = done
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				delete(s.passes, runID)
				s.mu.Unlock()
				close(done)
			}, nil
		}
		s.mu.Unlock()
		if s.onWait != nil {
			s.onWait(runID)
		}
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *Service) Retry(ctx context.Context, runID string) (bool, error) {
	end, err := s.beginPass(ctx, runID)
	if err != nil {
		return false, err
	}
	defer end()
	s.mu.Lock()
	debt, held := s.memory[runID]
	s.mu.Unlock()
	if s.afterRead != nil {
		s.afterRead(runID)
	}
	if held {
		if err := s.store(ctx, debt); err != nil {
			return false, err
		}
		s.mu.Lock()
		delete(s.memory, runID)
		s.mu.Unlock()
	}
	committed, err := s.commit(ctx, runID)
	if err != nil {
		return false, err
	}
	if committed != nil {
		if _, err := s.stamp(ctx, runID); err != nil {
			return false, err
		}
		s.d.Status.EmitBotStatus(ctx, ports.BotID(committed.BotID))
		return true, nil
	}
	stamped, err := s.stamp(ctx, runID)
	if err != nil {
		return false, err
	}
	if stamped {
		var run *db.Run
		if rerr := s.d.Store.Read(func(q db.CoreConn) (err error) {
			run, err = db.Fetch[db.Run](ctx, q, runID)
			return err
		}); rerr == nil && run != nil {
			s.d.Status.EmitBotStatus(ctx, ports.BotID(run.BotID))
		}
	}
	return stamped, nil
}

func (s *Service) Pending(runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, held := s.memory[runID]
	_, working := s.workers[runID]
	return held || working
}

func (s *Service) scheduleRetry(ctx context.Context, runID string) {
	s.mu.Lock()
	_, running := s.workers[runID]
	s.workers[runID] = running
	s.mu.Unlock()
	if running {
		return
	}
	s.d.Tasks.Go(context.WithoutCancel(ctx), "live apply debt retry", func(task context.Context) {
		finished := false
		defer func() {
			if !finished {
				s.mu.Lock()
				delete(s.workers, runID)
				s.mu.Unlock()
			}
		}()
		delay := firstRetry
		if s.d.Fast {
			delay = fastRetry
		}
		for {
			if err := s.d.Clock.Sleep(task, delay); err != nil {
				return
			}
			_, err := s.Retry(task, runID)
			if err == nil {
				if finished = s.finishWorker(runID); finished {
					return
				}
				continue
			}
			if errors.Is(err, sql.ErrNoRows) {
				slog.Warn("live-apply bookkeeping target run is gone; giving up", "run_id", runID)
				return
			}
			slog.Warn("live-apply DB-only retry is still pending", "run_id", runID, "error", err)
			delay = min(delay*2, maxRetry)
		}
	})
}

func (s *Service) finishWorker(runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.workers[runID] {
		s.workers[runID] = false
		return false
	}
	delete(s.workers, runID)
	return true
}

func (s *Service) Recover(ctx context.Context) error {
	var ids []string
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, RecoverSQL)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		slog.Warn("could not enumerate live-apply bookkeeping debt at startup", "error", err)
		return err
	}
	for _, id := range ids {
		s.scheduleRetry(ctx, id)
	}
	return nil
}

var _ prompt.LiveDebt = (*Service)(nil)

func missing(vs ...any) bool {
	for _, v := range vs {
		if v == nil {
			return true
		}
		r := reflect.ValueOf(v)
		if k := r.Kind(); (k == reflect.Pointer || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Interface || k == reflect.Slice) && r.IsNil() {
			return true
		}
	}
	return false
}
