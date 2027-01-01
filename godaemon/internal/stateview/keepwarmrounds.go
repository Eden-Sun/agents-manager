package stateview

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

func (b Builder) keepWarmRounds(ctx context.Context, projectMode string, bot db.Bot, run any, last *cacheclock.LastTurn) map[string]any {
	out := map[string]any{"keep_warm_rounds_max": nil, "keep_warm_rounds_left": nil}
	if !runtimepolicy.MayKeepWarmRounds(projectMode, &bot) {
		return out
	}
	if err := b.Store.Read(func(q db.CoreConn) (err error) {
		out, err = botstatus.KeepWarmRoundsFields(ctx, q, projectMode, bot, run, last, time.Now())
		return err
	}); err != nil {
		slog.Warn("cannot count keep-warm rounds; the fields are null", "bot_id", bot.ID, "error", err)
	}
	return out
}
