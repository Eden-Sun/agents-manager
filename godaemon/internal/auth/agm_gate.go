package auth

type gatePair struct {
	method  string
	pattern string
}

var agmGatePairs = []gatePair{
	{"GET", "/api/search/messages"},
	{"GET", "/api/supervisor"},
	{"GET", "/api/supervisor/approvals"},
	{"GET", "/api/supervisor/approvals/{id}/decide"},
	{"GET", "/api/supervisor/assignments"},
	{"GET", "/api/supervisor/assignments/{id}"},
	{"GET", "/api/supervisor/assignments/{id}/review"},
	{"GET", "/api/supervisor/build-inputs"},
	{"GET", "/api/supervisor/cli"},
	{"GET", "/api/supervisor/evidence"},
	{"GET", "/api/supervisor/fallback"},
	{"GET", "/api/supervisor/handoff"},
	{"GET", "/api/supervisor/health"},
	{"GET", "/api/supervisor/herdr-maintenance"},
	{"GET", "/api/supervisor/inbox"},
	{"GET", "/api/supervisor/incidents"},
	{"GET", "/api/supervisor/leases"},
	{"GET", "/api/supervisor/maintenance/safety"},
	{"GET", "/api/supervisor/ops-alerts"},
	{"GET", "/api/supervisor/persona"},
	{"GET", "/api/supervisor/responder"},
	{"GET", "/api/supervisor/responder/persona"},
	{"GET", "/api/supervisor/responder/setup"},
	{"GET", "/api/supervisor/responder/start"},
	{"GET", "/api/supervisor/responder/stop"},
	{"GET", "/api/supervisor/setup"},
	{"GET", "/api/supervisor/start"},
	{"GET", "/api/supervisor/state"},
	{"GET", "/api/supervisor/stop"},
	{"POST", "/api/supervisor/approvals/{id}/decide"},
	{"POST", "/api/supervisor/assignments/{id}/review"},
	{"POST", "/api/supervisor/cli"},
	{"POST", "/api/supervisor/fallback"},
	{"POST", "/api/supervisor/ops-alerts"},
	{"POST", "/api/supervisor/responder/setup"},
	{"POST", "/api/supervisor/responder/start"},
	{"POST", "/api/supervisor/responder/stop"},
	{"POST", "/api/supervisor/setup"},
	{"POST", "/api/supervisor/start"},
	{"POST", "/api/supervisor/stop"},
	{"PUT", "/api/supervisor/handoff"},
}

var handlerUserOnlyGET = []string{
	"/api/hosts/{name}/baseline/backups",
	"/api/hosts/{name}/baseline/plan",
	"/api/hosts/{name}/gh",
	"/api/hosts/{name}/identities/sync-plan",
	"/api/hosts/{name}/shells",
	"/api/hosts/{name}/shells/{pane_id}/login",
	"/api/hosts/{name}/shells/{pane_id}/terminal",
}
