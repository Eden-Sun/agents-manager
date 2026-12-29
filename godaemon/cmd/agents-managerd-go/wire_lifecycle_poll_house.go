package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/unsentdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/idlesleep"
)

type pollStuckHost struct{ c *core }

func (h pollStuckHost) EmitTurn(ctx context.Context, turn ports.TurnID) {
	h.c.lcPoll.messages.EmitTurn(ctx, turn)
}

func (h pollStuckHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	h.c.lcPoll.messages.EmitMessageAdded(ctx, bot, m)
}

func (h pollStuckHost) FlushQueuedLocked(ctx context.Context, guard ports.BotLockGuard) error {
	return h.c.lcSend.send.Queue.FlushQueuedLocked(ctx, guard)
}

func (h pollStuckHost) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return h.c.lcObs.roots.LocalTranscriptAllowed(ctx, bot, path)
}

func (h pollStuckHost) CodexExactReply(ctx context.Context, bot db.Bot, run db.Run, sent []string) (string, bool) {
	return codexrollout.ExactReply(ctx, h.c.lcRun.peers.CodexHistory(), bot, run, sent)
}

func (h pollStuckHost) CodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	return h.c.lcObs.roots.CodexHome(ctx, bot)
}

func (h pollStuckHost) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return poller.TurnEchoTexts(ctx, h.c.store, turn)
}

func (h pollStuckHost) AgyHolds(ctx context.Context, run db.Run, turn ports.TurnID) (bool, error) {
	screen, err := h.c.lcPoll.unsent.ReadScreen(ctx, run)
	if err != nil {
		return false, err
	}
	return h.c.lcPoll.agyBusy.ShouldHold(ctx, run, turn, screen), nil
}

func (h pollStuckHost) BeforeIdleClose(ctx context.Context, run db.Run, turn db.Turn) (stuckturns.Recovery, error) {
	return h.c.lcPoll.unsent.BeforeIdleClose(ctx, run, turn)
}

func (h pollStuckHost) HealFailedPaste(ctx context.Context, run db.Run, turn db.Turn) error {
	return h.c.lcPoll.unsent.HealFailedPaste(ctx, run, turn)
}

type pollDraftClient interface {
	unsentdraft.Client
	delivery.Typist
}

var errPollDraftClient = errors.New("the delivery client cannot submit a draft")

type pollDraftHost struct{ c *core }

func (h pollDraftHost) ClientFor(ctx context.Context, run db.Run) (unsentdraft.Client, error) {
	pane, err := h.c.lcSend.send.Delivery.Host.PaneFor(ctx, run)
	if err != nil {
		return nil, err
	}
	client, ok := pane.(pollDraftClient)
	if !ok {
		return nil, errPollDraftClient
	}
	return client, nil
}

func (h pollDraftHost) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	return h.c.hosts.auth.RunIfCurrent(ctx, fence, fn)
}

func (h pollDraftHost) DismissCodexCompletion(ctx context.Context, c unsentdraft.Client, pane, kind, screen, text string) (bool, error) {
	client, ok := c.(pollDraftClient)
	if !ok {
		return false, errPollDraftClient
	}
	return h.c.lcSend.send.Delivery.DismissCodexCompletion(ctx, client, pane, kind, screen, text)
}

func (h pollDraftHost) ObserveWorking(run ports.RunID) {
	h.c.lcPoll.stuck.Timers().Observe(run, "working", h.c.rt.Clock.MonoNow())
}

func (h pollDraftHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	h.c.lcPoll.messages.EmitMessageAdded(ctx, bot, m)
}

func (h pollDraftHost) EmitTurn(ctx context.Context, turn ports.TurnID) {
	h.c.lcPoll.messages.EmitTurn(ctx, turn)
}

func (h pollDraftHost) Emit(ctx context.Context, kind string, payload map[string]any) {
	if err := h.c.bus.Emit(ctx, kind, payload); err != nil {
		slog.Warn("event not emitted", "kind", kind, "error", err)
	}
}

type pollHousekeeping struct{ c *core }

func (h pollHousekeeping) SweepDeadPanes(ctx context.Context) {
	if h.c.maint.svc == nil {
		return
	}
	if active, err := h.c.maint.svc.HerdrMaintenanceActive(ctx); err != nil || active {
		return
	}
	var runs []db.Run
	if err := h.c.store.Read(func(q db.CoreConn) (err error) {
		runs, err = db.AllActiveRuns(ctx, q)
		return err
	}); err != nil {
		return
	}
	for _, run := range runs {
		if run.State != "running" || !h.c.lcRun.stop.PaneGone(ctx, run) {
			continue
		}
		if exit, _ := h.c.lcSend.send.Queue.MarkRunExited(ctx, run.ID, "pane gone"); exit != queue.ExitNotRecorded {
			slog.Warn("run's pane no longer exists; marked the run exited", "run", run.ID, "bot", run.BotID)
		}
	}
}

func (h pollHousekeeping) RetainRuns(_ context.Context, active []ports.RunID) {
	h.c.lcPoll.banners.RetainRuns(active)
	idlesleep.RetainRuns(active)
}

func (h pollHousekeeping) RevokeAllOrphanedQueuedTurns(ctx context.Context) {
	h.c.lcSend.send.Queue.RevokeAllOrphanedQueuedTurns(ctx)
}

func (h pollHousekeeping) SweepChildAlerts(ctx context.Context) {
	lcaux.SweepChildAlerts(ctx, h.c.lcRun.run.Alerts, lcaux.AlertRetry[:], func(fn func()) {
		h.c.rt.BgTasks.Go(ctx, "child alert", func(context.Context) { fn() })
	})
}

func (h pollHousekeeping) SweepChildDone(ctx context.Context) {
	if sweep := h.c.lcRun.peers.SweepChildDone; sweep != nil {
		sweep(ctx)
	}
}
