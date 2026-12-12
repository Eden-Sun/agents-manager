package main

import "log/slog"

const (
	gapStuckTurns     = "stuck turn sweep"
	gapPaneWatch      = "pane watch"
	gapCodexNotice    = "codex notice capture"
	gapAdoptedCapture = "adopted capture"
	gapTurnEvent      = "turn event"
	gapRemoveCreated  = "removing the files a promotion created"
	gapPushTranslate  = "webpush translator"
	gapBlockedReason  = "run.blocked_reason"
	gapToolsWrite     = "tools cache write"
)

var runnersGaps = map[string]string{
	gapStuckTurns:               "life：stuckturns.Service 尚未進 core；對帳後不補收卡住的回合",
	gapPaneWatch:                "events：c.events.runtime 建起來之前，對帳不訂閱 pane",
	gapCodexNotice:              "life：c.lcRun.peers.ScheduleCodexNoticeCapture 未指派",
	gapAdoptedCapture:           "life：c.lcRun.peers.StartChildOps 未指派",
	gapTurnEvent:                "life #2529：c.lcRun.peers.Messages 未指派，啟動復原不送 turn 事件、不寫系統訊息",
	gapRemoveCreated:            "promote 領域：Rust promote::remove_created 未移植",
	gapToolsWrite:               "host：tools.Cache 沒有匯出帶 fence 的寫入；額度探測得到的登入狀態與到期日不寫回快取（指派 quotaRun.writeFor）",
	"promote":                   "promote 領域：finalize_staged_transcript／create_promoted_bot 未移植；promote intent 留著重試",
	"HerdrPort.SessionSnapshot": "host：ports.HerdrPort 沒有 session.snapshot；runnerHerdr 認到有這個方法的實作就用，沒有時對帳與 pane 掃描整輪不做、不清任何紀錄",
	"probe sockets":             "host：HerdrProbeClients.Sockets 與 probews.Sessions.SocketOf；未接前探測用的 workspace 認不出來",
	"grok probe client":         "host：ports.HerdrPaneInfo 沒有 agent_status，grok 額度探測開不了 pane",
	"codex app-server":          "codex 額度與模型清單的 StdioSpawner；shadow 一律拒絕",
	"own shell panes":           "api：hostshell.Service 進 core 後，共用主機的 owned 要併入自己開的 shell pane；未接前那些 pane 當成別人的，不碰",
	"login prompt clear":        "life：loginprompt 的 clear 要接 c.hosts.recheck.ClearPrompt",
	gapPushTranslate:            "wire_translate.go：wireAIText 建好 msgtranslate.Service 後加一行 c.run.translate = translate（要同一顆，快取與每小時上限才共用）；未給前推播用原文",
	gapBlockedReason:            "life L7（#2564）：runwire.Peers.BlockedReason 未指派；未給前只認 agy 對話框與 Session paused，codex 對話框、Dangerous rm、權限確認的原因是空字串",
	"claude models API":         "讀 Claude 金鑰與外連在 shadow 一律拒絕；新模型通知只看本機清單",
	"shim refresh":              "host：主機連上後 remote purge 已接、shim refresh 未接",
	"isolated instance":         "life：c.lcRun.run.Base.Instance 是空的；remote trash／purge 與 Purger 用同一個值，切 live 前要給隔離實例名",
	"models-refresh":            "Rust 沒有週期迴圈，是 /models 沒命中快取時才起的單次工作；c.run.modelsRefresh 已建，api 的 models handler 要呼叫它",
	"events and herdrrecovery":  "pendingEventInputs.Reconcile、pendingRecoveryInputs.PassLock 可從 c.run.reconcile.runner 取，兩張表不在這件的檔案範圍",
	"herdr maintenance owned":   "pendingHerdrMaintInputs.Owned 可用 loadSupervisorOwned，表不在這件的檔案範圍",
}

func runnerHookUnwired(what string, args ...any) {
	slog.Warn("runner hook not wired; skipped", append([]any{"hook", what, "owner", runnersGaps[what]}, args...)...)
}
