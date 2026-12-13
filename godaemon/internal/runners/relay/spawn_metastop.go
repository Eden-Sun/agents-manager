package relay

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func (d *Deps) metaSpawnRefusal(ctx context.Context, bot *spawnBot, body SpawnBegin) *SpawnResult {
	if d.Config == nil || body.Purpose != "agent" {
		return nil
	}
	parentMeta := muse.IsMetaAPIBot(bot.Kind, bot.Model)
	childModel := strings.TrimSpace(body.Model)
	childMeta := childModel != "" && muse.IsMetaAPIBot(body.Kind, &childModel)
	if !parentMeta && !childMeta {
		return nil
	}
	snap, err := d.Config.Snapshot(ctx)
	if err != nil {
		r := fail(http.StatusConflict, "meta_api_auto_stop", muse.AutoStopMessage(""))
		return &r
	}
	now := time.Now()
	if d.Clock != nil {
		now = d.Clock.Now()
	}
	if due, _, atText := muse.AutoStopDue(snap.MuseAPI, now); due {
		r := fail(http.StatusConflict, "meta_api_auto_stop", muse.AutoStopMessage(atText))
		return &r
	}
	return nil
}
