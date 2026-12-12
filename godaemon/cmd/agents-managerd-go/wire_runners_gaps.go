package main

import "log/slog"

const (
	gapStuckTurns     = "stuck turn sweep"
	gapPaneWatch      = "pane watch"
	gapCodexNotice    = "codex notice capture"
	gapAdoptedCapture = "adopted capture"
	gapTurnEvent      = "turn event"
)

var runnersGaps = map[string]string{
	gapPaneWatch:        "events：c.events.runtime 建起來之前，對帳不訂閱 pane",
	"grok probe client": "host：ports.HerdrPaneInfo 沒有 agent_status，grok 額度探測開不了 pane",
	"codex app-server":  "codex 額度與模型清單的 StdioSpawner；shadow 一律拒絕",
	"claude models API": "讀 Claude 金鑰與外連在 shadow 一律拒絕；新模型通知只看本機清單",
}

func runnerHookUnwired(what string, args ...any) {
	slog.Warn("runner hook not wired; skipped", append([]any{"hook", what, "owner", runnersGaps[what]}, args...)...)
}
