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
	"probe sockets":             "host：HerdrProbeClients.Sockets 與 probews.Sessions.SocketOf；未接前探測用的 workspace 認不出來",
	"grok probe client":         "host：ports.HerdrPaneInfo 沒有 agent_status，grok 額度探測開不了 pane",
	"own shell panes":           "host：c.hostSvc.shells 已建，但 hostshell.Service 沒有不碰 herdr 就能讀登記表的方法（Rust own_shell_panes 回 workspace、pane）；有了之後在 loadSharedOwned 併入，未接前那些 pane 當成別人的，不碰",
	"isolated instance":         "life：c.lcRun.run.Base.Instance 是空的；remote trash／purge 與 Purger 用同一個值，切 live 前要給隔離實例名",
	"launcher codex app-server": "life：launcherSources 的 ModelSources.Spawn 沒給；啟動路徑沒命中模型快取時問不到本機 codex 清單，接 runnerSpawn{c}",
	"relay models-refresh":      "bots（wire_api_relay.go）：RouteGap 還在等名為 models-refresh 的迴圈，Rust 與這裡都沒有這個迴圈，開子 agent 的路由因此一直轉 Rust；改查 c.run.modelsRefresh",
}

func runnerHookUnwired(what string, args ...any) {
	slog.Warn("runner hook not wired; skipped", append([]any{"hook", what, "owner", runnersGaps[what]}, args...)...)
}
