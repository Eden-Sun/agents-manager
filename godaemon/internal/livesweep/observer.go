package livesweep

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agylive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/bgjobsobs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/groklive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

type Observer struct {
	Claude  claudelive.ObserveDeps
	Grok    groklive.SyncDeps
	Agy     agylive.SyncDeps
	Bases   *claudelive.Baselines
	AgyLive *agylive.Live
	Jobs    *bgjobsobs.Deps
}

func (o *Observer) Retain(_ context.Context, active []string) {
	if o.Jobs != nil {
		o.Jobs.RetainRuns(active)
	}
	o.Bases.RetainRuns(active)
	o.AgyLive.Banners.RetainRuns(active)
}

func (o *Observer) Observe(ctx context.Context, run db.Run, kind, screen string) {
	if run.PaneID == nil {
		return
	}
	pane := *run.PaneID
	switch kinds.Harness(kind) {
	case "grok":
		groklive.SyncRuntime(ctx, o.Grok, run.BotID, run.ID, pane, &screen)
	case "agy":
		o.observeJobs(ctx, run, kind, screen, pane)
		o.AgyLive.SyncRuntime(ctx, o.Agy, run.BotID, run.ID, pane, screen)
	case "claude", "codex":
		o.observeJobs(ctx, run, kind, screen, pane)
		if kinds.Harness(kind) == "claude" {
			o.Bases.Observe(ctx, o.Claude, run, screen)
		}
	}
}

func (o *Observer) observeJobs(ctx context.Context, run db.Run, kind, screen, pane string) {
	if o.Jobs != nil {
		o.Jobs.Observe(ctx, run, kind, screen, pane)
	}
}
