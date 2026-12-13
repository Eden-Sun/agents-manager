package prompt

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (o *Orchestrator) metaStopRefusal(ctx context.Context, bot db.Bot) *ports.LcError {
	if o.d.Config == nil || !muse.IsMetaAPIBot(bot.Kind, bot.Model) {
		return nil
	}
	snap, err := o.d.Config.Snapshot(ctx)
	if err != nil {
		return lcConflict(muse.AutoStopMessage(""), map[string]any{"reason": "meta_api_auto_stop_unreadable"})
	}
	now := time.Now()
	if o.d.Clock != nil {
		now = o.d.Clock.Now()
	}
	if due, _, atText := muse.AutoStopDue(snap.MuseAPI, now); due {
		return lcConflict(muse.AutoStopMessage(atText), map[string]any{"reason": "meta_api_auto_stop", "stop_at": atText})
	}
	return nil
}
