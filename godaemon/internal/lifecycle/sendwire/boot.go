package sendwire

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	LoopKeepWarm = "keep-warm"

	RecoverLiveDebtsOrder = 30
	RearmKeepWarmOrder    = 70
	RecoverLateProofOrder = 110
	RearmQueueOrder       = 115
)

type Loop struct {
	Name string
	Run  func(ctx context.Context)
}

type Step struct {
	Order int
	Name  string
	Run   func(ctx context.Context) error
}

func (w *Wiring) Loops() []Loop {
	return []Loop{
		{Name: LoopKeepWarm, Run: w.RunKeepWarm},
	}
}

func (w *Wiring) RecoverSteps() []Step {
	return []Step{
		{Order: RecoverLiveDebtsOrder, Name: "recover_live_apply_debts", Run: w.LiveDebt.Recover},
		{Order: RearmKeepWarmOrder, Name: "keepwarm rearm_windows", Run: func(ctx context.Context) error {
			_, err := w.KeepWarm.RearmWindows(ctx)
			return err
		}},
		{Order: RecoverLateProofOrder, Name: "lateproof recover", Run: func(ctx context.Context) error {
			_, err := w.Late.RecoverAtStartup(ctx)
			return err
		}},
		{Order: RearmQueueOrder, Name: "queue rearm_retries", Run: func(ctx context.Context) error {
			_, err := w.Queue.RearmRetries(ctx)
			return err
		}},
	}
}

const bootVersionDelay = time.Second

func (w *Wiring) SpawnBootVersionRead(ctx context.Context, fence *ports.HostFence, kind, botID, runID, paneID string) {
	if kind != "codex" {
		return
	}
	w.env.RT.BgTasks.Go(context.WithoutCancel(ctx), "codex-live", func(task context.Context) {
		delay := bootVersionDelay
		if w.env.Fast {
			delay = time.Millisecond
		}
		boot := live.BootVersion{Store: w.env.Store, Delay: delay, Current: func() bool { return fence == nil || w.current(task, *fence) }}
		live.RememberBootVersion(task, boot, kind, botID, runID, func(ctx context.Context) (string, bool) {
			var run *db.Run
			if err := w.env.Store.Read(func(q db.CoreConn) (err error) {
				run, err = db.Fetch[db.Run](ctx, q, runID)
				return err
			}); err != nil || run == nil {
				return "", false
			}
			c, err := w.clientForRun(ctx, *run)
			if err != nil || (fence != nil && !c.fence.SameAuthority(*fence)) {
				return "", false
			}
			screen, err := c.ReadVisible(ctx, paneID, liveScreenRows)
			return screen, err == nil
		})
	})
}
