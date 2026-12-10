package lcaux

import (
	"context"
	"log/slog"
	"time"
)

func SweepChildAlerts(ctx context.Context, deps AlertDeps, spawn func(name string, fn func(context.Context)), retry []time.Duration) int {
	runs, err := BlockedChildren(ctx, deps.Store)
	if err != nil {
		slog.Warn("child alert sweep: could not list blocked children; next round", "error", err)
		return 0
	}
	started := 0
	for _, run := range runs {
		if deps.State.IsWorking(run.BotID) {
			continue
		}
		started++
		release := deps.State.StartWorking(run.BotID)
		spawn("child-alert:"+run.BotID, func(ctx context.Context) {
			defer release()
			KeepTelling(ctx, deps, run, retry)
		})
	}
	return started
}
