package stuckturns

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const localHost = "local"

type Recovery int

const (
	Proceed Recovery = iota
	Wait
	Failed
)

type Host interface {
	EmitTurn(ctx context.Context, turn ports.TurnID)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	FlushQueuedLocked(ctx context.Context, guard ports.BotLockGuard) error
	LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool
	CodexExactReply(ctx context.Context, bot db.Bot, run db.Run, sent []string) (string, bool)
	CodexHome(ctx context.Context, bot db.Bot) (string, bool)
	TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error)
	AgyHolds(ctx context.Context, run db.Run, turn ports.TurnID) (bool, error)
	BeforeIdleClose(ctx context.Context, run db.Run, turn db.Turn) (Recovery, error)
	HealFailedPaste(ctx context.Context, run db.Run, turn db.Turn) error
}

type Housekeeping interface {
	SweepDeadPanes(ctx context.Context)
	RetainRuns(ctx context.Context, active []ports.RunID)
	RevokeAllOrphanedQueuedTurns(ctx context.Context)
	SweepChildAlerts(ctx context.Context)
	SweepChildDone(ctx context.Context)
}

type Deps struct {
	Store *db.CoreStore
	Clock ports.Clock
	Locks ports.BotLock
	Files ports.LocalFS
	Tasks ports.BgTasks
	Host  Host
	House Housekeeping
}

type Service struct {
	d      Deps
	timers *IdleTimers
	once   sync.Once
}

func New(d Deps) *Service {
	return &Service{d: d, timers: NewIdleTimers()}
}

func (s *Service) Timers() *IdleTimers { return s.timers }

func (s *Service) wallAt(now ports.MonoTime) time.Time {
	return s.d.Clock.Now().Add(-s.d.Clock.Since(now))
}

func (s *Service) RunSweeper() {
	s.once.Do(func() {
		s.d.Tasks.Go(context.Background(), "stuck-turn-sweeper", s.SweepLoop)
	})
}

func (s *Service) SweepLoop(ctx context.Context) {
	for {
		if err := s.d.Clock.Sleep(ctx, SweepEvery); err != nil {
			return
		}
		s.d.House.SweepDeadPanes(ctx)
		s.Sweep(ctx, nil)
		s.forgetEndedRuns(ctx)
		s.d.House.RevokeAllOrphanedQueuedTurns(ctx)
		s.d.House.SweepChildAlerts(ctx)
		s.d.House.SweepChildDone(ctx)
	}
}

func (s *Service) forgetEndedRuns(ctx context.Context) {
	var ids []ports.RunID
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM runs WHERE state IN ('starting','running','stopping')")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		slog.Warn("could not list active runs; per-run idle state not pruned this round", "error", err)
		return
	}
	s.timers.RetainRuns(ids)
	s.d.House.RetainRuns(ctx, ids)
}
