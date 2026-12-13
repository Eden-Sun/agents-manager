package prompt

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (o *Orchestrator) metaStopRefusal(ctx context.Context, bot db.Bot) *ports.LcError {
	if o.d.Config == nil || !muse.IsMetaAPIBot(bot.Kind, bot.Model) {
		return nil
	}
	snap, err := o.d.Config.Snapshot(ctx)
	if err != nil {
		return lcConflict(muse.AutoStopMessage(""), map[string]any{})
	}
	now := time.Now()
	if o.d.Clock != nil {
		now = o.d.Clock.Now()
	}
	if due, _, atText := muse.AutoStopDue(snap.MuseAPI, now); due {
		return lcConflict(muse.AutoStopMessage(atText), map[string]any{"stop_at": atText})
	}
	return nil
}

func metaSwitchRefusal(bot db.Bot, run db.Run) *ports.LcError {
	if switched, ok := muse.SwitchedMetaModel(bot.Kind, bot.Model, run.RuntimeModel); ok {
		return lcConflict(muse.ModelSwitchedMessage(switched), map[string]any{"model": switched})
	}
	return nil
}

func (o *Orchestrator) metaLaunchedRefusal(ctx context.Context, bot db.Bot, run db.Run) *ports.LcError {
	if o.d.Config == nil || muse.IsMetaAPIBot(bot.Kind, bot.Model) {
		return nil
	}
	stale := run.LaunchRev != nil && *run.LaunchRev != launchrev.Of(bot)
	if !muse.LaunchedMetaAPI(bot.Kind, bot.Model, run.RuntimeModel, stale) {
		return nil
	}
	snap, err := o.d.Config.Snapshot(ctx)
	if err != nil {
		return lcConflict(muse.AutoStopMessage(""), map[string]any{})
	}
	now := time.Now()
	if o.d.Clock != nil {
		now = o.d.Clock.Now()
	}
	if due, _, atText := muse.AutoStopDue(snap.MuseAPI, now); due {
		return lcConflict(muse.AutoStopMessage(atText), map[string]any{"stop_at": atText})
	}
	return nil
}
