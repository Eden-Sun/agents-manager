package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

var botRoutesWithoutATableVerdict = []string{
	"GET /api/bots/{id}/messages",
	"GET /api/bots/{id}/preview",
	"GET /api/bots/{id}/scratchpad",
	"GET /api/bots/{id}/scratchpad/file",
	"GET /api/bots/{id}/terminal",
	"GET /api/capabilities",
	"GET /api/identity-prefs",
	"GET /api/integration-updates",
	"GET /api/kind-prefs",
	"GET /api/models",
	"GET /api/projects/{id}/git",
	"GET /api/projects/{id}/issues",
	"GET /api/projects/{id}/issues/{number}",
	"GET /api/projects/{id}/ledger",
	"GET /api/projects/{id}/lineage",
	"GET /api/projects/{id}/lineage/stats",
	"GET /api/projects/{id}/peers",
	"GET /api/projects/{id}/submodules",
	"GET /api/quota",
	"GET /api/relay-requests",
	"GET /api/relay/resolve",
	"GET /api/release-triage",
	"GET /api/settings/time-zone",
	"GET /api/spawn-authority",
	"GET /api/state",
	"GET /api/upstream-updates",
	"PATCH /api/projects/{id}/ledger/{item_id}",
	"PATCH /api/projects/{id}/lineage/claim/{claim_id}",
	"POST /api/bots/{id}/member",
	"POST /api/bots/{id}/prompt",
	"POST /api/deploy/now",
	"POST /api/hosts/{name}/cli-update",
	"POST /api/hosts/{name}/herdr-integration",
	"POST /api/hosts/{name}/herdr-update",
	"POST /api/judge/collision-check",
	"POST /api/pane-authorize",
	"POST /api/projects/{id}/ledger",
	"POST /api/projects/{id}/lineage",
	"POST /api/projects/{id}/lineage/advance",
	"POST /api/projects/{id}/lineage/claim",
	"POST /api/projects/{id}/lineage/claim/{claim_id}/abandon",
	"POST /api/projects/{id}/lineage/retire",
	"POST /api/projects/{id}/members",
	"POST /api/release-triage/verdicts",
	"POST /api/services/daemon-swap/probe/{id}",
	"POST /api/services/daemon-swap/restart-window",
	"POST /api/services/herdr-upgrade/notify",
	"POST /api/services/herdr-upgrade/resume/{id}",
	"POST /api/supervisor/herdr-maintenance/end",
	"POST /api/supervisor/herdr-maintenance/open",
	"POST /api/supervisor/inbox/{id}/ack",
	"POST /api/supervisor/leases/{resource}/acquire",
	"POST /api/supervisor/leases/{resource}/release",
	"POST /api/supervisor/leases/{resource}/renew",
	"POST /api/supervisor/persona/adopt-embedded",
	"POST /api/update-chain",
	"PUT /api/bots/{id}/role",
}

func TestABotReachableRouteNeedsATableVerdictUnlessItIsOnTheKnownList(t *testing.T) {
	newLiveAuthzFixture(t)
	var open []string
	for _, r := range deps.RouteTable() {
		if base := r.Access &^ deps.LiveService; base != deps.UserAndBot && base != deps.UserBotAndService {
			continue
		}
		if auth.BotRoutePolicy(r.Method, r.Pattern) != "" || auth.IsAgmGatedPattern(r.Pattern) {
			continue
		}
		open = append(open, r.Method+" "+r.Pattern)
	}
	slices.Sort(open)
	known := slices.Clone(botRoutesWithoutATableVerdict)
	slices.Sort(known)
	var added, gone []string
	for _, r := range open {
		if !slices.Contains(known, r) {
			added = append(added, r)
		}
	}
	for _, r := range known {
		if !slices.Contains(open, r) {
			gone = append(gone, r)
		}
	}
	if len(added) > 0 {
		t.Errorf("these routes accept any authenticated bot and have no entry in auth/policy_table.go or the AGM gate; give each a verdict there (the known list is for the routes that predate this rule and only shrinks):\n%s", strings.Join(added, "\n"))
	}
	if len(gone) > 0 {
		t.Errorf("these routes now have a verdict or are gone; remove them from botRoutesWithoutATableVerdict:\n%s", strings.Join(gone, "\n"))
	}
}
