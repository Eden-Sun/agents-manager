package main

import "log/slog"

const (
	gapStuckTurns     = "stuck turn sweep"
	gapPaneWatch      = "pane watch"
	gapCodexNotice    = "codex notice capture"
	gapAdoptedCapture = "adopted capture"
	gapTurnEvent      = "turn event"
	gapPushTexts      = "webpush texts"
)

var runnersGaps = map[string]string{
	gapPaneWatch:        "events：c.events.runtime 建起來之前，對帳不訂閱 pane",
	"codex app-server":  "codex 額度與模型清單的 StdioSpawner；shadow 一律拒絕",
	gapPushTexts:        "webpush 的 PushWorth（judge 的值不值得通知）、Translator（msgtranslate.Service 還留在 wireAIText 裡）、BlockedText（life）未給：該推的照推、用原文；補在 c.misc.push",
	"claude models API": "讀 Claude 金鑰與外連在 shadow 一律拒絕；新模型通知只看本機清單",
	"isolated instance": "life：c.lcRun.run.Base.Instance 是空的；remote trash／purge 與 Purger 用同一個值，切 live 前要給隔離實例名",
	"models-refresh":    "Rust 沒有週期迴圈，是 /models 沒命中快取時才起的單次工作；c.run.modelsRefresh 已建，api 的 models handler 要呼叫它",
}

func runnerHookUnwired(what string, args ...any) {
	slog.Warn("runner hook not wired; skipped", append([]any{"hook", what, "owner", runnersGaps[what]}, args...)...)
}
