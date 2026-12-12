package main

var supP2Routes = map[string][]string{
	"herdr-maintenance": {
		"POST /api/supervisor/herdr-maintenance/open",
		"POST /api/supervisor/herdr-maintenance/end",
		"POST /api/services/herdr-upgrade/notify",
		"POST /api/services/herdr-upgrade/resume/{id}",
	},
	"release-triage": {
		"POST /api/release-triage/auto",
		"POST /api/release-triage/dispatched",
		"POST /api/release-triage/publish",
		"POST /api/release-triage/verdicts",
	},
	"supervisor": {
		"PUT /api/supervisor/handoff",
		"POST /api/supervisor/inbox/{id}/ack",
		"POST /api/supervisor/ops-alerts",
		"PUT /api/supervisor/persona",
		"POST /api/supervisor/persona/adopt-embedded",
		"POST /api/supervisor/setup",
		"POST /api/supervisor/start",
		"POST /api/supervisor/stop",
		"POST /api/supervisor/fallback",
		"POST /api/supervisor/assignments",
		"POST /api/supervisor/assignments/{id}/review",
		"POST /api/supervisor/approvals",
		"POST /api/supervisor/approvals/{id}/decide",
		"POST /api/supervisor/leases/{resource}/acquire",
		"POST /api/supervisor/leases/{resource}/renew",
		"POST /api/supervisor/leases/{resource}/release",
	},
}
