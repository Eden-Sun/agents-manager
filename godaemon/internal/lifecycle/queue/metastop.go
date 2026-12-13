package queue

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func (s *Service) metaAutoStopped(ctx context.Context, bot db.Bot) bool {
	if !muse.IsMetaAPIBot(bot.Kind, bot.Model) {
		return false
	}
	if s.metaSwitched(ctx, bot) {
		slog.Warn("Meta API bot 的模型已被切換，排隊訊息保留不送", "bot", bot.ID)
		return true
	}
	if s.d.Config == nil {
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

func (s *Service) metaSwitched(ctx context.Context, bot db.Bot) bool {
	var runtime *string
	err := s.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT runtime_model FROM runs WHERE bot_id=? AND state='running' ORDER BY rowid DESC LIMIT 1", bot.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&runtime)
		}
		return rows.Err()
	})
	if err != nil {
		return false
	}
	_, switched := muse.SwitchedMetaModel(bot.Kind, bot.Model, runtime)
	return switched
}
