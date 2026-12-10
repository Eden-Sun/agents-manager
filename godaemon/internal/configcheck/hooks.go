package configcheck

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Hooks struct {
	Log *slog.Logger
	FS  ports.LocalFS
}

func (Hooks) ValidateProjection(next config.Config) error { return Validate(next) }

func (h Hooks) AuditExternalChange(ctx context.Context, path string, old, next config.Config) {
	h.logger().LogAttrs(ctx, slog.LevelWarn, "config.toml changed outside this daemon; reloaded before applying update", h.attrs(ctx, path, old, next)...)
}

func (h Hooks) AuditWrite(ctx context.Context, path string, old, next config.Config) {
	h.logger().LogAttrs(ctx, slog.LevelInfo, "config.toml written", h.attrs(ctx, path, old, next)...)
}

func (h Hooks) logger() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

func (h Hooks) attrs(ctx context.Context, path string, old, next config.Config) []slog.Attr {
	d := ConfigDiff(old, next)
	mtime, size := h.fileMeta(ctx, path)
	return []slog.Attr{
		slog.String("http", HTTPCaller(ctx)),
		slog.Int("bots_before", d.BotsBefore),
		slog.Int("bots_after", d.BotsAfter),
		slog.Any("removed_bots", d.RemovedBots),
		slog.Any("added_bots", d.AddedBots),
		slog.Int("projects_before", d.ProjectsBefore),
		slog.Int("projects_after", d.ProjectsAfter),
		slog.Any("removed_projects", d.RemovedProjects),
		slog.Any("added_projects", d.AddedProjects),
		slog.String("mtime", mtime),
		slog.String("size", size),
	}
}

func (h Hooks) fileMeta(ctx context.Context, path string) (string, string) {
	if h.FS == nil {
		return "-", "-"
	}
	info, err := h.FS.Stat(ctx, path)
	if err != nil {
		return "-", "-"
	}
	return info.ModTime().UTC().Format("2006-01-02T15:04:05.000Z"), strconv.FormatInt(info.Size(), 10)
}
