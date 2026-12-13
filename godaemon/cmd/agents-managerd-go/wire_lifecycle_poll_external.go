package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func (c *core) wirePollExternal(state poller.StoreState) {
	w := &c.lcPoll
	w.external = poller.NewExternalTurns(poller.ExternalDeps{
		DB: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock, State: state, Relays: c.relayStore, Host: pollExternalHost{c},
		IdleEvidence: func(ctx context.Context, run db.Run) bool {
			rt, err := c.lcObs.hooks.runtime()
			if err != nil {
				return false
			}
			return rt.tracker.ScreenProvesIdle(ctx, run)
		},
	})
	w.hookless = poller.NewHookless(poller.HooklessDeps{
		Fallback: w.fallback, State: state, Clock: c.rt.Clock, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks, Relays: c.relayStore,
		Sync: func(ctx context.Context, run ports.RunID) (transcript.Synced, error) {
			rt, err := c.lcObs.hooks.runtime()
			if err != nil {
				return transcript.Synced{}, err
			}
			return rt.transcript.Sync(ctx, run)
		},
	})
	c.lcRun.captureHookless = func(ctx context.Context, run ports.RunID, bot ports.BotID, seed bool) error {
		if _, err := c.lcObs.hooks.runtime(); err != nil {
			return err
		}
		_, err := w.hookless.Capture(ctx, run, bot, seed)
		return err
	}
	c.events.in.ExternalTurns = w.external
	c.events.in.Transcript = w.hookless
}

type pollExternalHost struct{ c *core }

var _ poller.ExternalHost = pollExternalHost{}

func (h pollExternalHost) LiveApply(run ports.RunID, edge ports.MonoTime) poller.LiveApply {
	m := h.c.lcSend.send.LiveWindows.Match(run, edge)
	out := poller.LiveApply{SentLine: m.SentLine}
	switch m.Kind {
	case prompt.LiveApplyInProgressOrOverlapped:
		out.Kind = poller.LiveApplyOverlapped
	case prompt.LiveApplyRecentTail:
		out.Kind = poller.LiveApplyRecentTail
	case prompt.LiveApplyNone:
		out.Kind = poller.LiveApplyNone
	}
	return out
}

func (h pollExternalHost) StartedByCLI(ctx context.Context, bot db.Bot, path string) bool {
	return transcriptread.StartedByCLI(ctx, h.c.rt.LocalFS, h.c.lcObs.roots.For(bot), bot.Kind, path)
}

func (h pollExternalHost) ReadPane(ctx context.Context, run db.Run, source ports.PaneReadSource, lines uint32) (string, error) {
	client, err := h.c.pollClientFor(ctx, run)
	if err != nil {
		return "", err
	}
	r, err := client.read(ctx, pollDeref(run.PaneID), source, lines)
	return r.Text, err
}

func (h pollExternalHost) ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	h.c.lcPoll.progress.ArmProgress(ctx, run, bot, turn)
}

func (h pollExternalHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	h.c.lcPoll.messages.EmitMessageAdded(ctx, bot, m)
}

func (h pollExternalHost) EmitTurn(ctx context.Context, turn ports.TurnID) {
	h.c.lcPoll.messages.EmitTurn(ctx, turn)
}
