package lateproof

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Client interface {
	ReadComposer(ctx context.Context, pane string) (string, error)
	ReadVisible(ctx context.Context, pane string, lines uint32) (string, error)
}

type Host interface {
	ClientFor(ctx context.Context, run db.Run) (Client, error)
	Evidence(ctx context.Context, kind string, proof delivery.Proof, offset uint64, screen, text string) (int, error)
	BoxEmpty(kind, screen, text string) bool
	HasHookActivity(ctx context.Context, bot ports.BotID, since string, turn ports.TurnID) bool
	IsScreenBusy(text string) bool
	EmitTurn(ctx context.Context, turn ports.TurnID)
	ArmStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
}

type Deps struct {
	Store *db.CoreStore
	Clock ports.Clock
	Tasks ports.BgTasks
	Host  Host
	Every time.Duration
	Times int
}

type Service struct {
	d   Deps
	mu  sync.Mutex
	reg *registry
}

func New(d Deps) *Service {
	if d.Every == 0 {
		d.Every = CheckEvery
	}
	if d.Times == 0 {
		d.Times = Checks
	}
	return &Service{d: d, reg: newRegistry()}
}

func (s *Service) Note(run ports.RunID, p Pending) {
	now := s.d.Clock.MonoNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := s.reg.pruneExpired(now)
	if evicted := s.reg.insert(run, p, now); removed > 0 || evicted {
		slog.Debug("late proof memory registry pruned", "removed_expired", removed, "evicted_oldest", evicted, "pending", len(s.reg.byRun))
	}
}

func (s *Service) PendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reg.byRun)
}

func (s *Service) Clear(run ports.RunID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reg.remove(run)
}

func (s *Service) Sweep(ctx context.Context) (memory int, durable int64, err error) {
	return s.SweepAt(ctx, db.Now(), s.d.Clock.MonoNow())
}

func (s *Service) SweepAt(ctx context.Context, wall string, mono ports.MonoTime) (int, int64, error) {
	var removed int64
	active := map[ports.RunID]bool{}
	err := s.write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, `DELETE FROM late_proof_pending AS p
          WHERE p.expires_at <= ?
             OR NOT EXISTS (
                 SELECT 1 FROM turns t JOIN runs r ON r.id = p.run_id
                  WHERE t.id = p.turn_id AND t.run_id = p.run_id
                    AND t.status = 'in_flight' AND t.delivery IN ('pending','unknown','ok')
                    AND r.state = 'running' AND r.pane_id = p.pane)`, wall)
		if err != nil {
			return err
		}
		removed, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	err = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT DISTINCT r.id FROM runs r JOIN turns t ON t.run_id = r.id
          WHERE r.state = 'running' AND t.status = 'in_flight' AND t.delivery IN ('pending','unknown','ok')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			active[id] = true
		}
		return rows.Err()
	})
	if err != nil {
		return 0, 0, err
	}
	s.mu.Lock()
	memory := s.reg.sweep(mono, active)
	s.mu.Unlock()
	return memory, removed, nil
}

func (s *Service) Arm(run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	s.mu.Lock()
	p, ok := s.reg.take(run, s.d.Clock.MonoNow())
	s.mu.Unlock()
	if ok {
		s.armPending(run, bot, turn, p)
	}
}

func (s *Service) ArmAfterOwedWrite(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	s.mu.Lock()
	p, ok := s.reg.takeForTurn(run, turn)
	s.mu.Unlock()
	if ok {
		s.armPending(run, bot, turn, p)
		return
	}
	s.d.Tasks.Go(ctx, "late-proof-restore", func(life context.Context) {
		if _, err := s.restoreOwedFromDurableAt(life, run, bot, turn, db.Now()); err != nil {
			slog.Warn("could not restore late proof after owed unknown write", "run", run, "turn", turn, "error", err)
		}
	})
}

func (s *Service) armPending(run ports.RunID, bot ports.BotID, turn ports.TurnID, p Pending) {
	s.d.Tasks.Go(context.Background(), "late-proof-watch", func(life context.Context) {
		s.Watch(life, run, bot, turn, p)
	})
}
