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
	gapPaneWatch:                "events：c.events.runtime 建起來之前，對帳不訂閱 pane",
	"grok probe client":         "host：ports.HerdrPaneInfo 沒有 agent_status，grok 額度探測開不了 pane",
	"launcher codex app-server": "life：launcherSources 的 ModelSources.Spawn 沒給；啟動路徑沒命中模型快取時問不到本機 codex 清單，接 runnerSpawn{c}",
	"relay models-refresh":      "bots（wire_api_relay.go）：RouteGap 還在等名為 models-refresh 的迴圈，Rust 與這裡都沒有這個迴圈，開子 agent 的路由因此一直轉 Rust；改查 c.run.modelsRefresh",
}

func runnerHookUnwired(what string, args ...any) {
	slog.Warn("runner hook not wired; skipped", append([]any{"hook", what, "owner", runnersGaps[what]}, args...)...)
}
