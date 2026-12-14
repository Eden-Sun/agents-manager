package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const upstreamOutageReason = "upstream_api_outage"

func upstreamOutageAlert(bot db.Bot, run ports.RunID, turn ports.TurnID, retry classify.UpstreamRetry) (string, map[string]any) {
	key := fmt.Sprintf("ops_alert:daemon:%s:%s:%s", upstreamOutageReason, run, turn)
	payload := supervisorinbox.OpsAlertPayload(upstreamOutageReason, bot.Name, map[string]any{
		"bot_id":   bot.ID,
		"bot_name": bot.Name,
		"run_id":   string(run),
		"turn_id":  string(turn),
		"kind":     bot.Kind,
		"status":   retry.Status,
		"attempt":  retry.Attempt,
		"max":      retry.Max,
	}, fmt.Sprintf("`%s`（%s）的 CLI 在回合中持續重試上游 API 的 %d 錯誤，已到第 %d／%d 次：%s。這不是 bot 當機，是上游服務中斷，畫面還在重試，沒有被 daemon 中斷。", bot.Name, bot.Kind, retry.Status, retry.Attempt, retry.Max, retry.Row),
		"等上游恢復，CLI 重試成功後會自己繼續；等不下去再手動中斷這回合或換備援模型。")
	return key, payload
}

func (e pollEffects) UpstreamOutage(ctx context.Context, bot db.Bot, run ports.RunID, turn ports.TurnID, retry classify.UpstreamRetry) {
	key, payload := upstreamOutageAlert(bot, run, turn, retry)
	botID := bot.ID
	if _, _, err := supervisorinbox.PushOpsAlert(ctx, e.c.store, key, &botID, payload); err != nil {
		slog.Warn("could not queue the upstream outage ops_alert", "bot", bot.ID, "run", run, "turn", turn, "error", err)
	}
}
