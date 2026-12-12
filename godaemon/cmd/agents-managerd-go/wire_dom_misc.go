package main

type miscDomain struct {
	run       runnersWiring
	apibot    apibotWiring
	share     shareWiring
	preview   previewWiring
	misc      miscWiring
	events    eventsWiring
	livesweep livesweepWiring
}

func (d miscDomain) wirings() []wiring {
	return []wiring{
		{"run", d.run},
		{"apibot", d.apibot},
		{"share", d.share},
		{"preview", d.preview},
		{"misc", d.misc},
		{"events", d.events},
		{"livesweep", d.livesweep},
	}
}

var miscAllowedNil = map[string]string{
	"events.project": "bot_status 投影要等 pendingStatusInputs 清空、rt.HostRuntime（W6）接上才建得起來；齊了 wireEvents 一定會建，測試 TestBotStatusProjectionIsBuiltFromTheInstancesOtherDomainsHandIn 守這條",
	"events.runtime": "StatusPath、CloseHandler、Worker、GlobalLoop 要等 bot_status 投影建好、pendingEventInputs 清空才建得起來；清空後 wireEvents 一定會建，測試 TestEventsRuntimeIsBuiltOnceEveryInputIsWired 守這條",
}

var miscPendingPorts = map[string]string{}

var miscLoops = map[string]string{
	"quota-codex-poller":      "W2",
	"quota-claude-poller":     "W2",
	"quota-grok-poller":       "W2",
	"quota-muse-poller":       "W2",
	"quota-agy-poller":        "W2",
	"agy-login-watcher":       "W2",
	"agy-identity-poller":     "W2",
	"agy-kickstart":           "W2",
	"reset-credit-expiry":     "W2",
	"memstat":                 "W2",
	"models-refresh":          "W2",
	"default-session-poller":  "W2",
	"autostart-pane-gone":     "W2",
	"remote-purge":            "W2",
	"background-stuck":        "W2",
	"pane-scanner":            "W2",
	"build-scheduler-sweeper": "W2",
	"build-counts-push":       "W2",
	"webpush-incident":        "W2",
	"webpush-main":            "W2",
	"webpush-new-models":      "W2",
	"webpush-reset-credits":   "W2",
	"message-pretranslate":    "W2",
	"db-optimize":             "W2",
	"db-pool":                 "W2",
	"apibot-retention":        "W4",
	"apibot-sweeper":          "W4",
	"share-portal-listener":   "W5",
	"share-budget-ticker":     "W5",
	"share-outbox-keeper":     "W5",
	"preview-watcher":         "W5",
	"events-global":           "W8",
	"hook-inbox-worker":       "W8",
	"status-repair":           "W8",
	"title-poller":            "W8",
	"update-watcher":          "W8",
	"upstream-update":         "W8",
	"claude-session-watch":    "W8",
}
