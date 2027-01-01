package botstatus

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

func KeepWarmRoundsFields(ctx context.Context, q db.CoreConn, projectMode string, bot db.Bot, run any, last *cacheclock.LastTurn, now time.Time) (map[string]any, error) {
	out := map[string]any{"keep_warm_rounds_max": nil, "keep_warm_rounds_left": nil}
	limit, err := runtimepolicy.ManualKeepWarmRounds(ctx, q, projectMode, &bot)
	if err != nil || limit == 0 {
		return out, err
	}
	var anchor *string
	if view, ok := run.(map[string]any); ok {
		if at, ok := view["last_api_at"].(string); ok {
			anchor = &at
		}
	} else {
		anchor = cacheclock.Derive(bot.Kind, nil, nil, last, nil, rstime.Time{Instant: now}.ISOMillis())
	}
	var used int64
	if anchor != nil {
		if used, err = cacheclock.KeepWarmRoundsSince(ctx, q, bot.ID, *anchor); err != nil {
			return out, err
		}
	}
	out["keep_warm_rounds_max"], out["keep_warm_rounds_left"] = limit, max(limit-used, 0)
	return out, nil
}
