package stateview

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
)

func (b Builder) keepWarmRounds(ctx context.Context, projectMode string, bot db.Bot, run any, last *cacheclock.LastTurn) (map[string]any, error) {
	out := map[string]any{"keep_warm_rounds_max": nil, "keep_warm_rounds_left": nil}
	if !runtimepolicy.MayKeepWarmRounds(projectMode, &bot) {
		return out, nil
	}
	err := b.Store.Read(func(q db.CoreConn) (err error) {
		out, err = botstatus.KeepWarmRoundsFields(ctx, q, projectMode, bot, run, last, time.Now())
		return err
	})
	return out, err
}
