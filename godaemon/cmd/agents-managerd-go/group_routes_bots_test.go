package main

var botsGroupRoutes = map[string][]string{
	"core": {
		"POST /api/bots/{id}/answer-prompt",
		"POST /api/bots/{id}/api-session/retire",
		"POST /api/bots/{id}/attachments",
		"POST /api/bots/{id}/login",
		"POST /api/bots/{id}/low-priority",
		"POST /relay/kids",
		"POST /api/bots/{id}/abort",
		"POST /api/bots/{id}/compact",
		"POST /api/bots/{id}/interrupt",
		"POST /api/bots/{id}/keep-warm/skip",
		"POST /api/bots/{id}/keys",
		"POST /api/bots/{id}/prompt",
		"POST /api/bots/{id}/recheck-status",
		"POST /api/bots/{id}/send-queued-now",
		"POST /api/bots/{id}/suggestion/accept",
		"POST /api/bots/{id}/text",
		"POST /api/turns/{id}/abandon",
		"POST /api/turns/{id}/send-now",
		"POST /api/turns/{id}/withdraw",
		"POST /relay/announce",
		"POST /relay/pane",
		"POST /relay/spawn/abort",
		"POST /relay/spawn/begin",
		"POST /relay/spawn/claim",
		"POST /relay/spawn/finish",
	},
	"drafts": {
		"PUT /api/drafts/{key}",
	},
	"readmarks": {
		"POST /api/bots/{id}/read",
	},
	"outbox": {
		"GET /api/bots/{id}/outbox",
		"GET /api/bots/{id}/outbox/file",
		"DELETE /api/bots/{id}/outbox/file",
		"POST /api/bots/{id}/outbox/ticket",
		"GET /api/bots/{id}/local-image",
	},
}
