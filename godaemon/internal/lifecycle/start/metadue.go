package start

import (
	"context"
	"errors"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func (s *Service) metaLaunchDue(ctx context.Context, bot db.Bot) error {
	if s.d.Config == nil || !muse.IsMetaAPIBot(bot.Kind, bot.Model) {
		return nil
	}
	snap, err := s.d.Config.Snapshot(ctx)
	if err != nil {
		return errors.New(muse.AutoStopStartMessage(""))
	}
	now := time.Now()
	if s.d.Clock != nil {
		now = s.d.Clock.Now()
	}
	if due, _, atText := muse.AutoStopDue(snap.MuseAPI, now); due {
		return errors.New(muse.AutoStopStartMessage(atText))
	}
	return nil
}
