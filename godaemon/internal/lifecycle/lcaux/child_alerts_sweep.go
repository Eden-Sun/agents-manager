package lcaux

import (
	"context"
	"log/slog"
	"time"
)

func SweepChildAlerts(ctx context.Context, deps AlertDeps, retry []time.Duration, spawn func(func())) int {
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
		if spawn == nil {
			KeepTelling(ctx, deps, run, nil)
			release()
			continue
		}
		spawn(func() {
			defer release()
			KeepTelling(ctx, deps, run, retry)
		})
	}
	return started
}
