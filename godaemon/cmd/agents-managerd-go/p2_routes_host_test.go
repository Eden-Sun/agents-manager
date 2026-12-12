package main

var hostP2Routes = map[string][]string{
	"prefs": {
		"PUT /api/identities/{name}/disabled",
		"PUT /api/identities/{name}/agy-kickstart",
		"PUT /api/kinds/{kind}/disabled",
	},
	"cclass": {
		"PUT /api/settings/time-zone",
		"PUT /api/settings/auto-update",
		"PUT /api/settings/external-access",
		"POST /api/bots/{id}/promote",
		"PUT /api/bots/{id}/promote",
		"PATCH /api/bots/{id}/promote",
		"DELETE /api/bots/{id}/promote",
		"DELETE /api/hosts/{name}/shell-identities/{identity}",
		"POST /api/order",
		"POST /api/hosts/{name}/shells",
		"DELETE /api/hosts/{name}/shells/{pane_id}",
		"POST /api/hosts/{name}/shells/{pane_id}/text",
		"POST /api/hosts/{name}/shells/{pane_id}/login/code",
		"POST /api/hosts/{name}/shells/{pane_id}/keys",
		"POST /api/bots/update-restart",
		"DELETE /api/bots/update-restart",
	},
	"hostcrud": {
		"POST /api/hosts",
		"DELETE /api/hosts/{name}",
		"POST /api/hosts/{name}/reconnect",
		"POST /api/hosts/{name}/tools/refresh",
		"POST /api/hosts/{name}/baseline/apply",
		"POST /api/hosts/{name}/baseline/restore",
	},
	"hostgh": {
		"POST /api/hosts/{name}/gh/login",
		"POST /api/hosts/{name}/gh/cancel",
	},
	"hostlogin": {
		"POST /api/hosts/{name}/identities/{identity}/login",
		"POST /api/hosts/{name}/identities/{identity}/logout",
		"POST /api/hosts/{name}/identities/{identity}/recheck",
		"POST /api/hosts/{name}/agy/logout",
		"POST /api/hosts/{name}/kinds/{kind}/logout",
		"POST /api/hosts/{name}/kinds/{kind}/prelogin-update",
		"POST /api/hosts/{name}/tools/install",
	},
	"hostupdate": {
		"POST /api/hosts/{name}/cli-update",
	},
	"hostherdr": {
		"GET /api/integration-updates",
		"POST /api/hosts/{name}/herdr-update",
		"POST /api/hosts/{name}/herdr-integration",
	},
	"hostchain": {
		"POST /api/hosts/{name}/agy/install",
		"POST /api/update-chain",
		"POST /api/bots/restart-idle",
		"PATCH /api/bots/restart-idle",
		"DELETE /api/bots/restart-idle",
	},
	"hostidentity": {
		"POST /api/identities",
		"DELETE /api/identities/{name}",
		"POST /api/hosts/{name}/identities/sync",
	},
}
