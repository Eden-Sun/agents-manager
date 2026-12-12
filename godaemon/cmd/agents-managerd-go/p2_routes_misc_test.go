package main

var miscP2Routes = map[string][]string{
	"updates-read": {
		"GET /api/changelog",
		"GET /api/upstream-updates",
	},
	"build-remote": {
		"GET /api/build/remote",
		"PUT /api/build/remote",
		"POST /api/build/remote/test",
		"POST /api/build/remote/install-toolchain",
	},
	"ai-text": {
		"POST /api/bots/{id}/voice/transcriptions",
		"POST /api/messages/{id}/translate",
		"POST /api/messages/{id}/translate-report",
		"POST /api/pending-questions/translate",
	},
	"ai-api": {
		"GET /api/claude-api/settings",
		"GET /api/claude-api/cap",
		"GET /api/claude-api/balance",
		"GET /api/openai-api/settings",
		"GET /api/openai-api/balance",
	},
	"misc-writes": {
		"POST /api/push/subscriptions",
		"DELETE /api/push/subscriptions",
		"POST /api/push/test",
		"PUT /api/push/settings",
		"POST /api/push/presence",
		"PUT /api/judge/settings",
		"POST /api/judge/collision-check",
		"POST /api/mem/processes/kill",
		"GET /api/mem/processes/pane",
		"GET /api/codex/stop-hook",
		"POST /api/codex/stop-hook/trust",
	},
	"share": {
		"GET /api/bots/{id}/share",
		"POST /api/bots/{id}/share",
		"POST /api/bots/{id}/share/rotate",
	},
	"preview": {
		"POST /api/bots/{id}/preview",
		"DELETE /api/bots/{id}/preview",
		"POST /api/bots/{id}/preview/ticket",
	},
	"build": {
		"POST /build-slots/acquire",
		"POST /build-slots/renew",
		"POST /build-slots/release",
	},
	"misc": {
		"PUT /api/model-mode",
		"GET /api/fs/dirs",
		"POST /api/fs/dirs",
		"GET /api/attachments/{id}",
	},
	"quota": {
		"POST /api/quota/probe",
		"POST /api/quota/reset-credit/use",
		"PUT /api/quota/reset-credit/snooze",
		"DELETE /api/quota/reset-credit/snooze",
	},
	"misc-reads": {
		"GET /api/judge/settings",
		"GET /api/judge/shadow",
		"GET /api/mem",
		"GET /api/quota",
		"GET /api/models",
		"GET /api/mem/processes",
		"GET /api/push/vapid-key",
		"GET /api/push/subscriptions",
		"GET /api/push/settings",
	},
}
