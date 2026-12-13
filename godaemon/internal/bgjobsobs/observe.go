package bgjobsobs

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

type Deps struct {
	Counts        *lcaux.BackgroundCounts
	Services      func(ctx context.Context, run db.Run, pane string) uint32
	Reconcile     func(runID string, screen uint32) uint32
	RetainHooks   func(active []string)
	EmitBotStatus func(ctx context.Context, botID string)
	MuseShells    func(ctx context.Context, run db.Run, pane string) (uint32, bool)
}

func (d Deps) Observe(ctx context.Context, run db.Run, kind, screen, pane string) {
	n := lcaux.ParseBackgroundJobs(kind, screen)
	if n > 0 && (kind == "claude" || kind == kinds.MuseClaude) && d.Services != nil {
		s := d.Services(ctx, run, pane)
		if s > n {
			s = n
		}
		n -= s
	}
	if (kind == "claude" || kind == kinds.MuseClaude) && d.Reconcile != nil {
		n = d.Reconcile(run.ID, n)
	}
	d.record(ctx, run, kind, n)
}

func (d Deps) record(ctx context.Context, run db.Run, kind string, n uint32) {
	if d.Counts.Record(run.ID, n) {
		slog.Info("background jobs changed", "run", run.ID, "bot", run.BotID, "kind", kind, "background_jobs", n)
		if d.EmitBotStatus != nil {
			d.EmitBotStatus(ctx, run.BotID)
		}
	}
}

func (d Deps) ReadOnce(ctx context.Context, run db.Run, kind string, read func(ctx context.Context, run db.Run, lines uint32) (string, bool)) (uint32, bool) {
	if kind == muse.Kind {
		if run.State != "running" || run.PaneID == nil || d.MuseShells == nil {
			return 0, false
		}
		n, ok := d.MuseShells(ctx, run, *run.PaneID)
		if ok {
			d.record(ctx, run, kind, n)
		}
		return n, ok
	}
	if !d.Refresh(ctx, run, kind, read) {
		return 0, false
	}
	return d.Counts.Known(run.ID)
}

func (d Deps) RetainRuns(active []string) { d.Counts.RetainRuns(active, d.RetainHooks) }

func (d Deps) Refresh(ctx context.Context, run db.Run, kind string, read func(ctx context.Context, run db.Run, lines uint32) (string, bool)) bool {
	if run.State != "running" || ((kind != "claude" && kind != kinds.MuseClaude) && kind != "codex" && kind != "agy" && kind != muse.Kind) || run.PaneID == nil {
		return false
	}
	if kind == muse.Kind {
		if d.MuseShells == nil {
			return false
		}
		n, ok := d.MuseShells(ctx, run, *run.PaneID)
		if ok {
			d.record(ctx, run, kind, n)
		}
		return ok
	}
	text, ok := read(ctx, run, 80)
	if !ok {
		return false
	}
	d.Observe(ctx, run, kind, text, *run.PaneID)
	return true
}
