package bgjobsobs

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
)

type Deps struct {
	Counts        *lcaux.BackgroundCounts
	Services      func(ctx context.Context, run db.Run, pane string) uint32
	Reconcile     func(runID string, screen uint32) uint32
	RetainHooks   func(active []string)
	EmitBotStatus func(ctx context.Context, botID string)
}

func (d Deps) Observe(ctx context.Context, run db.Run, kind, screen, pane string) {
	n := lcaux.ParseBackgroundJobs(kind, screen)
	if n > 0 && kind == "claude" && d.Services != nil {
		s := d.Services(ctx, run, pane)
		if s > n {
			s = n
		}
		n -= s
	}
	if kind == "claude" && d.Reconcile != nil {
		n = d.Reconcile(run.ID, n)
	}
	if d.Counts.Record(run.ID, n) {
		slog.Info("background jobs changed", "run", run.ID, "bot", run.BotID, "kind", kind, "background_jobs", n)
		if d.EmitBotStatus != nil {
			d.EmitBotStatus(ctx, run.BotID)
		}
	}
}

func (d Deps) RetainRuns(active []string) { d.Counts.RetainRuns(active, d.RetainHooks) }

func (d Deps) Refresh(ctx context.Context, run db.Run, kind string, read func(ctx context.Context, run db.Run, lines uint32) (string, bool)) bool {
	if run.State != "running" || (kind != "claude" && kind != "codex" && kind != "agy") || run.PaneID == nil {
		return false
	}
	text, ok := read(ctx, run, 80)
	if !ok {
		return false
	}
	d.Observe(ctx, run, kind, text, *run.PaneID)
	return true
}
