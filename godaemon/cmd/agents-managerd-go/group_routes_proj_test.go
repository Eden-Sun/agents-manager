package main

var projGroupRoutes = map[string][]string{
	"core": {
		"DELETE /api/projects/{id}",
		"PATCH /api/projects/{id}",
		"PUT /api/projects/{id}/work-mode",
		"POST /api/projects",
		"POST /api/projects/{id}/bots",
		"POST /api/projects/{id}/members",
	},
	"lineage": {
		"POST /api/projects/{id}/lineage",
		"POST /api/projects/{id}/lineage/advance",
		"POST /api/projects/{id}/lineage/retire",
		"POST /api/projects/{id}/lineage/claim",
		"PATCH /api/projects/{id}/lineage/claim/{claim_id}",
		"POST /api/projects/{id}/lineage/claim/{claim_id}/abandon",
	},
	"github": {
		"POST /api/projects/{id}/github/refresh",
	},
	"ledger": {
		"GET /api/projects/{id}/ledger",
		"POST /api/projects/{id}/ledger",
		"PATCH /api/projects/{id}/ledger/{item_id}",
	},
	"projgit": {
		"POST /api/projects/{id}/git/commit",
		"POST /api/projects/{id}/git/push",
		"POST /api/projects/{id}/git/pull",
	},
	"schedules": {
		"POST /api/projects/{id}/schedules",
		"POST /api/projects/{id}/schedules/rebind",
		"PATCH /api/schedules/{id}",
		"DELETE /api/schedules/{id}",
		"POST /api/schedules/{id}/run",
		"PUT /api/bots/{id}/base-snapshot",
		"DELETE /api/bots/{id}/base-snapshot",
		"POST /api/bots/{id}/base-snapshot/build",
	},
}
