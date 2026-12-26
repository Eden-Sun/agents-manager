package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexwarnings"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const warningsPageLines = 120

type warningsPane struct {
	apiPane
	pane string
}

func (p warningsPane) Styled(ctx context.Context) (string, error) {
	r, err := p.herdr.PaneReadANSI(ctx, p.fence, p.session, p.pane, ports.PaneReadVisible, warningsPageLines)
	return r.Text, err
}

func (p warningsPane) Key(ctx context.Context, key string) error {
	return p.herdr.PaneSendKeys(ctx, p.fence, p.session, p.pane, []string{key})
}

func (c *core) considerCodexWarnings(runID, screen string) {
	count, seen := codexstatus.WarningCount(screen)
	if !seen {
		return
	}
	var run *db.Run
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](context.Background(), q, runID)
		return err
	}); err != nil || run == nil || !c.lcPoll.warnings.Due(run.BotID, run.ID, count) {
		return
	}
	c.rt.BgTasks.Go(c.lifetime(), "codex warnings read", func(ctx context.Context) {
		c.readCodexWarnings(ctx, run.BotID, run.ID)
	})
}

func (c *core) readCodexWarnings(ctx context.Context, botID, runID string) {
	var run *db.Run
	var bot *db.Bot
	err := c.lcPoll.warnings.Run(ctx, botID, runID, codexwarnings.Session{
		TryLock: func() (func(), bool) {
			guard, ok := c.rt.BotLock.TryLockBot(botID)
			if !ok {
				return nil, false
			}
			return guard.Unlock, true
		},
		Target: func(ctx context.Context) (codexwarnings.Pane, bool) {
			if c.phone != nil && c.phone.View(botID, nil)["mode"] != voicecall.PhoneOff {
				return nil, false
			}
			busy := true
			if err := c.store.Read(func(q db.CoreConn) (err error) {
				if run, err = db.ActiveRun(ctx, q, botID); err != nil || run == nil {
					return err
				}
				if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil {
					return err
				}
				inFlight, err := db.InFlightTurn(ctx, q, run.ID)
				if err != nil {
					return err
				}
				queued, err := db.QueuedTurnForBot(ctx, q, botID)
				busy = inFlight != nil || queued != nil
				return err
			}); err != nil || busy || run == nil || run.ID != runID || bot == nil || bot.Kind != "codex" || run.PaneID == nil ||
				run.State != "running" || (run.AgentStatus != "idle" && run.AgentStatus != "done") {
				return nil, false
			}
			pane, ok := c.apiPaneForRun(ctx, *run)
			return warningsPane{pane, *run.PaneID}, ok
		},
		Store: func(ctx context.Context, entries []string) error {
			return poller.RecordCodexWarnings(ctx, (pollEffects{c}).noticeDeps(), *bot, *run, entries)
		},
	})
	if err != nil {
		slog.Warn("codex warnings read failed; not retrying until the count changes", "bot_id", botID, "run", runID, "error", err)
	}
}
