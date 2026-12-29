package main

type miscDomain struct {
	run       runnersWiring
	apibot    apibotWiring
	share     shareWiring
	preview   previewWiring
	misc      miscWiring
	events    eventsWiring
	livesweep livesweepWiring
	updates   updatesWiring
	ai        aiWiring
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
		{"updates", d.updates},
		{"ai", d.ai},
	}
}

var miscAllowedNil = map[string]string{}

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
	"quota-week-ratio":        "W2",
	"codex-cold-backfill":     "W2",
	"reset-credit-expiry":     "W2",
	"memstat":                 "W2",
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
	"models-slots":            "W2",
	"webpush-claude-aliases":  "W2",
	"webpush-reset-credits":   "W2",
	"message-pretranslate":    "W2",
	"voice-call":              "W2",
	"db-optimize":             "W2",
	"db-pool":                 "W2",
	"history-retention":       "W2",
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
	"upstream-refresh":        "M2b",
	"codex-reset":             "R",
	"claude-session-watch":    "W8",
	"claude-console-balance":  "M20",
	"openai-console-balance":  "M20",
}
