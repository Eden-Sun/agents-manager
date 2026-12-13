package queue

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func (s *Service) metaAutoStopped(ctx context.Context, bot db.Bot) bool {
	if s.d.Config == nil || !muse.IsMetaAPIBot(bot.Kind, bot.Model) {
		return false
	}
	snap, err := s.d.Config.Snapshot(ctx)
	if err != nil {
		slog.Warn("讀不到 muse_api 設定，先不送出 Meta API bot 的排隊訊息", "bot", bot.ID, "error", err)
		return true
	}
	due, _, atText := muse.AutoStopDue(snap.MuseAPI, s.d.Clock.Now())
	if due {
		slog.Info("Meta API bot 已到期自動停止，排隊訊息保留不送", "bot", bot.ID, "stop_at", atText)
	}
	return due
}
