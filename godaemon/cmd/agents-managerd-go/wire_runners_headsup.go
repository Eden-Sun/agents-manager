package main

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
)

func (c *core) captureIdleHeadsUp(ctx context.Context, runID, screen string) {
	if !strings.Contains(screen, "Heads up, you have") {
		return
	}
	var run *db.Run
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil || run == nil {
		return
	}
	guard, err := c.rt.BotLock.LockBot(ctx, run.BotID)
	if err != nil {
		return
	}
	defer guard.Unlock()
	if err := poller.CaptureCodexHeadsUp(ctx, (pollEffects{c}).noticeDeps(), run.BotID, run.ID); err != nil {
		slog.Debug("codex heads-up capture failed", "bot_id", run.BotID, "run", run.ID, "error", err)
	}
}
