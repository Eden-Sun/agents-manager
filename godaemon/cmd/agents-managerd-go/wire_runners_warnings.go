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

type warningsMemory struct{ c *core }

func (m warningsMemory) Update(ctx context.Context, runID string, edit func(*codexwarnings.Memo) bool) error {
	return m.c.store.Write(ctx, func(q db.CoreConn) error {
		run, err := db.Fetch[db.Run](ctx, q, runID)
		if err != nil || run == nil {
			return err
		}
		memo := codexwarnings.DecodeMemo(run.StatusJSON)
		if !edit(&memo) {
			return nil
		}
		next, err := codexwarnings.EncodeMemo(run.StatusJSON, memo)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "UPDATE runs SET status_json = ? WHERE id = ?", next, runID)
		return err
	})
}

func (c *core) considerCodexWarnings(runID, screen string) {
	count, seen := codexstatus.WarningCount(screen)
	open := codexwarnings.PageOpen(screen)
	if !seen && !open {
		return
	}
	var run *db.Run
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](context.Background(), q, runID)
		return err
	}); err != nil || run == nil {
		return
	}
	if open {
		if codexwarnings.DecodeMemo(run.StatusJSON).Unclosed != 0 {
			c.rt.BgTasks.Go(c.lifetime(), "codex warnings close", func(ctx context.Context) {
				c.closeCodexWarnings(ctx, run.BotID, run.ID)
			})
		}
		return
	}
	due, err := c.lcPoll.warnings.Due(c.lifetime(), run.ID, count)
	if err != nil || !due {
		return
	}
	c.rt.BgTasks.Go(c.lifetime(), "codex warnings read", func(ctx context.Context) {
		c.readCodexWarnings(ctx, run.BotID, run.ID)
	})
}

func (c *core) warningsLock(botID string) func() (func(), bool) {
	return func() (func(), bool) {
		guard, ok := c.rt.BotLock.TryLockBot(botID)
		if !ok {
			return nil, false
		}
		return guard.Unlock, true
	}
}

func (c *core) phoneHolds(botID string) bool {
	return c.phone != nil && c.phone.View(botID, nil)["mode"] != voicecall.PhoneOff
}

func (c *core) closeCodexWarnings(ctx context.Context, botID, runID string) {
	err := c.lcPoll.warnings.Recover(ctx, runID, codexwarnings.Session{
		TryLock: c.warningsLock(botID),
		Target: func(ctx context.Context) (codexwarnings.Pane, bool) {
			var run *db.Run
			if c.phoneHolds(botID) {
				return nil, false
			}
			if err := c.store.Read(func(q db.CoreConn) (err error) {
				run, err = db.ActiveRun(ctx, q, botID)
				return err
			}); err != nil || run == nil || run.ID != runID || run.PaneID == nil || run.State != "running" {
				return nil, false
			}
			pane, ok := c.apiPaneForRun(ctx, *run)
			return warningsPane{pane, *run.PaneID}, ok
		},
	})
	if err != nil {
		slog.Warn("codex warnings page could not be closed; trying again at the next read", "bot_id", botID, "run", runID, "error", err)
	}
}

func (c *core) readCodexWarnings(ctx context.Context, botID, runID string) {
	var run *db.Run
	var bot *db.Bot
	err := c.lcPoll.warnings.Run(ctx, runID, codexwarnings.Session{
		TryLock: c.warningsLock(botID),
		Target: func(ctx context.Context) (codexwarnings.Pane, bool) {
			if c.phoneHolds(botID) {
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
