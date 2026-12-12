package stop

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (p *Purger) removeMuseStartFiles(ctx context.Context, bot ports.BotID, dir string) {
	var ids []string
	err := p.Store.Read(func(q db.CoreConn) (err error) {
		ids, err = db.MuseStartRunsToPrune(ctx, q, string(bot), "", false)
		return err
	})
	if err != nil {
		slog.Warn("could not list muse runs of a deleted bot; their start files are left in place", "bot", bot, "error", err)
		return
	}
	for _, err := range muse.RemoveStartFiles(ctx, p.FS, dir, ids) {
		slog.Warn("could not clean up a muse start file of a deleted bot", "bot", bot, "error", err)
	}
}
