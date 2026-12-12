package apierrnudge

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Wire struct {
	DB          *db.CoreStore
	Clock       ports.Clock
	Locks       ports.BotLock
	CaptureHost turnerror.CaptureHost
	HoldOf      func(bot ports.BotID) (time.Time, bool)
	QueueNudge  func(ctx context.Context, conv, bot, text, crid, from string) (string, error)
	FlushQueue  func(bot ports.BotID)
	Go          func(fn func())
	Lifetime    context.Context
}

func (w Wire) Service() *Service {
	facts := Facts{DB: w.DB, HoldOf: func(bot string) *time.Time {
		if w.HoldOf == nil {
			return nil
		}
		at, ok := w.HoldOf(ports.BotID(bot))
		if !ok {
			return nil
		}
		return &at
	}}
	return NewService(Deps{
		State:    New(),
		Lifetime: w.Lifetime,
		Sleep: func(ctx context.Context, d time.Duration) bool {
			select {
			case <-w.Clock.After(d):
				return true
			case <-ctx.Done():
				return false
			}
		},
		Now: w.Clock.Now,
		LockBot: func(ctx context.Context, bot string) (func(), error) {
			g, err := w.Locks.LockBot(ctx, ports.BotID(bot))
			if err != nil {
				return nil, err
			}
			return g.Unlock, nil
		},
		Capture: func(ctx context.Context, bot, run string) (bool, error) {
			return turnerror.Capture(ctx, w.DB, w.CaptureHost, bot, run)
		},
		ArmFacts:     facts.ArmFacts,
		VerdictInput: facts.VerdictInput,
		QueueNudge: func(ctx context.Context, bot, text, crid string) (string, error) {
			conv, err := turnerror.EnsureConversation(ctx, w.DB, bot)
			if err != nil {
				return "", err
			}
			return w.QueueNudge(ctx, conv, bot, text, crid, agentrelay.DaemonSender)
		},
		FlushQueue: func(bot string) { w.FlushQueue(ports.BotID(bot)) },
		Go:         w.Go,
	})
}

func (s *Service) AfterAPIStopFailure(bot ports.BotID, run ports.RunID) {
	s.AfterStopFailure(context.Background(), string(bot), string(run))
}

func (s *Service) CaptureAfterFallback(ctx context.Context, bot ports.BotID, run ports.RunID) error {
	captured, err := s.d.Capture(ctx, string(bot), string(run))
	if err != nil {
		return err
	}
	if captured {
		s.Arm(ctx, string(bot), string(run))
	}
	return nil
}

func (s *Service) CancelAPIErrorNudge(bot ports.BotID) { s.Cancel(string(bot)) }
