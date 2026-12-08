package runstate

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type SettleKind string

const (
	SettleReconcile     SettleKind = "reconcile"
	SettleFinishStop    SettleKind = "finish_stop"
	SettleBackToRunning SettleKind = "back_to_running"
	SettleRelabel       SettleKind = "relabel"
)

type Settle struct {
	Kind  SettleKind
	Stuck string
	From  string
	To    string
}

func (s Settle) Pending(state string) bool {
	switch s.Kind {
	case SettleReconcile:
		return state == s.Stuck
	case SettleFinishStop:
		return state == "stopping" || state == "exited"
	case SettleBackToRunning:
		return state == "stopping"
	case SettleRelabel:
		return state == s.From
	}
	return false
}

var settleDelays = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second}

type SettleDeps struct {
	Store     *db.CoreStore
	Locks     ports.BotLock
	Clock     ports.Clock
	Tasks     ports.BgTasks
	Status    func(ctx context.Context, bot ports.BotID)
	Reconcile func(ctx context.Context, host ports.HostID) error
	Finish    func(ctx context.Context, runID ports.RunID)
}

type Settler struct {
	d SettleDeps

	mu       sync.Mutex
	settling map[string]bool
}

func NewSettler(d SettleDeps) (*Settler, error) {
	if d.Store == nil || d.Locks == nil || d.Clock == nil || d.Tasks == nil || d.Status == nil || d.Reconcile == nil || d.Finish == nil {
		return nil, errors.New("runstate.NewSettler：SettleDeps 每個欄位都必填")
	}
	return &Settler{d: d, settling: make(map[string]bool)}, nil
}

func (s *Settler) claim(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settling[key] {
		return false
	}
	s.settling[key] = true
	return true
}

func (s *Settler) release(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.settling, key)
}

func (s *Settler) Schedule(runID ports.RunID, how Settle) {
	slog.Warn("run state is not committed; retrying in the background", "run", runID, "how", how.Kind)
	key := runID + "/" + string(how.Kind)
	if !s.claim(key) {
		return
	}
	s.d.Tasks.Go(context.Background(), "run-state-settle", func(ctx context.Context) {
		defer s.release(key)
		for _, delay := range settleDelays {
			if s.d.Clock.Sleep(ctx, delay) != nil || ctx.Err() != nil {
				return
			}
			if s.Once(ctx, runID, how) {
				return
			}
		}
		slog.Error("run state still not settled after retries; the next reconcile takes it", "run", runID, "how", how.Kind)
	})
}

func (s *Settler) run(ctx context.Context, runID ports.RunID) (*db.Run, error) {
	var run *db.Run
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	})
	return run, err
}

func (s *Settler) Once(ctx context.Context, runID ports.RunID, how Settle) bool {
	run, err := s.run(ctx, runID)
	if err != nil {
		return false
	}
	if run == nil || !how.Pending(run.State) {
		return true
	}
	switch how.Kind {
	case SettleReconcile:
		var host string
		if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
			host, err = db.BotHost(ctx, q, run.BotID)
			return err
		}); err != nil {
			return false
		}
		if err := s.d.Reconcile(ctx, host); err != nil {
			slog.Warn("reconcile retry failed", "run", runID, "host", host, "error", err)
		}
	case SettleFinishStop:
		s.d.Finish(ctx, runID)
	case SettleBackToRunning, SettleRelabel:
		guard, err := s.d.Locks.LockBot(ctx, run.BotID)
		if err != nil {
			return false
		}
		defer guard.Unlock()
		if ctx.Err() != nil {
			return false
		}
		var moved Moved
		err = s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
			if how.Kind == SettleRelabel {
				moved, err = Relabel(ctx, q, runID, how.From, how.To)
			} else {
				moved, err = Transition(ctx, q, runID, []string{"stopping"}, "running", nil)
			}
			return err
		})
		if how.Kind == SettleRelabel {
			if err != nil {
				slog.Warn("relabel retry failed", "run", runID, "error", err)
				return false
			}
			if moved == Applied {
				s.d.Status(ctx, run.BotID)
			}
			return true
		}
		if err == nil {
			s.d.Status(ctx, run.BotID)
		}
	}
	after, err := s.run(ctx, runID)
	if err != nil {
		return false
	}
	return after == nil || !how.Pending(after.State)
}
