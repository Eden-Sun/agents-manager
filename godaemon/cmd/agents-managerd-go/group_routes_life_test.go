package main

var lifeGroupRoutes = map[string][]string{
	"bot-ops": {
		"POST /api/bots/{id}/fork",
		"POST /api/bots/{id}/restore",
		"POST /api/bots/{id}/credential/rotate",
		"POST /api/bots/{id}/pane/move-to-tab",
		"PUT /api/bots/{id}/role",
	},
	"core": {
		"DELETE /api/bots/{id}",
		"PATCH /api/bots/{id}",
		"POST /api/bots/{id}/member",
		"POST /api/bots/{id}/restart",
		"POST /api/bots/{id}/start",
		"POST /api/bots/{id}/stop",
		"POST /hook/{provider}",
	},
	"panes": {
		"POST /api/panes/{id}/adopt",
		"POST /api/panes/{id}/close",
		"POST /api/panes/{id}/focus",
		"PUT /api/panes/{id}/alias",
		"POST /api/pane-authorize",
	},
	"rewind": {
		"POST /api/bots/{id}/rewind",
	},
}
