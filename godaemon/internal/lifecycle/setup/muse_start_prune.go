package setup

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func (d Deps) pruneLocalMuseStart(ctx context.Context, dir, botID, runID string) {
	ids, err := db.MuseStartRunsToPrune(ctx, d.DB, botID, runID, true)
	if err != nil {
		logger.Warn("could not list old muse runs; their start files are left in place", "bot", botID, "error", err)
		return
	}
	for _, err := range muse.RemoveStartFiles(ctx, d.FS, dir, ids) {
		logger.Warn("could not clean up an old muse start file", "bot", botID, "error", err)
	}
}

func (d Deps) pruneRemoteMuseStart(ctx context.Context, h Host, botDir, botID, runID string) {
	ids, err := db.MuseStartRunsToPrune(ctx, d.DB, botID, runID, true)
	if err != nil {
		logger.Warn("could not list old muse runs; their remote start files are left in place", "bot", botID, "host", h.Name, "error", err)
		return
	}
	script, err := muse.RemoveStartFilesScript(botDir, ids)
	if err != nil {
		logger.Warn("could not build the remote muse cleanup", "bot", botID, "host", h.Name, "error", err)
		return
	}
	if _, err := d.sshExec(ctx, h, script); err != nil {
		logger.Warn("could not clean up old remote muse start files", "bot", botID, "host", h.Name, "error", err)
	}
}
