package deps

import (
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

type childRule int

const (
	childToRust childRule = iota
	childServed
	childRefused
)

var childRules = map[string]childRule{
	"GET /api/bots/{id}/preview":             childServed,
	"GET /api/bots/{id}/scratchpad":          childServed,
	"GET /api/bots/{id}/scratchpad/file":     childServed,
	"GET /api/bots/{id}/terminal":            childServed,
	"GET /api/capabilities":                  childServed,
	"GET /api/healthz":                       childServed,
	"GET /api/identity-prefs":                childServed,
	"GET /api/kind-prefs":                    childServed,
	"GET /api/projects/{id}/git":             childServed,
	"GET /api/projects/{id}/issues":          childServed,
	"GET /api/projects/{id}/issues/{number}": childServed,
	"GET /api/projects/{id}/ledger":          childServed,
	"GET /api/projects/{id}/lineage":         childServed,
	"GET /api/projects/{id}/lineage/stats":   childServed,
	"GET /api/projects/{id}/peers":           childServed,
	"GET /api/projects/{id}/schedules":       childServed,
	"GET /api/projects/{id}/submodules":      childServed,
	"GET /api/relay-requests":                childServed,
	"GET /api/relay/resolve":                 childServed,
	"GET /api/release-triage":                childServed,
	"GET /api/schedules/{id}":                childServed,
	"GET /api/schedules/{id}/history":        childServed,
	"GET /api/session":                       childServed,
	"GET /api/settings/time-zone":            childServed,
	"GET /api/state":                         childServed,
	"POST /relay/pane":                       childServed,
	"POST /relay/spawn/abort":                childServed,
	"POST /relay/spawn/begin":                childServed,
	"POST /relay/spawn/finish":               childServed,

	"GET /api/attachments/{id}":                       childRefused,
	"GET /api/bots/update-restart":                    childRefused,
	"GET /api/bots/{id}/api-usage":                    childRefused,
	"GET /api/bots/{id}/api_fresh_target":             childRefused,
	"GET /api/bots/{id}/base-snapshot":                childRefused,
	"GET /api/bots/{id}/local-image":                  childRefused,
	"GET /api/bots/{id}/outbox":                       childRefused,
	"GET /api/bots/{id}/outbox/file":                  childRefused,
	"GET /api/bots/{id}/turns/{turn_id}/api-timeline": childRefused,
	"GET /api/build-slots":                            childRefused,
	"GET /api/codex/stop-hook":                        childRefused,
	"GET /api/deploy/status":                          childRefused,
	"GET /api/drafts":                                 childRefused,
	"GET /api/fs/dirs":                                childRefused,
	"GET /api/hosts/{name}/baseline/backups":          childRefused,
	"GET /api/hosts/{name}/baseline/plan":             childRefused,
	"GET /api/hosts/{name}/gh":                        childRefused,
	"GET /api/hosts/{name}/identities/sync-plan":      childRefused,
	"GET /api/hosts/{name}/shells":                    childRefused,
	"GET /api/hosts/{name}/shells/{pane_id}/login":    childRefused,
	"GET /api/hosts/{name}/shells/{pane_id}/terminal": childRefused,
	"GET /api/intents":                                childRefused,
	"GET /api/mem/processes/pane":                     childRefused,
	"GET /api/messages/{id}/translate-record":         childRefused,
	"GET /api/model-mode":                             childRefused,
	"GET /api/panes":                                  childRefused,
	"GET /api/projects/{id}/deleted-bots":             childRefused,
	"GET /api/projects/{id}/panes":                    childRefused,
	"GET /api/settings/auto-update":                   childRefused,
	"GET /api/settings/external-access":               childRefused,
	"GET /api/spawn-authority":                        childRefused,
	"GET /api/translate-records":                      childRefused,

	"GET /api/bots/{id}/composer-draft":             childToRust,
	"GET /api/bots/{id}/messages":                   childToRust,
	"GET /api/bots/{id}/pending-question":           childToRust,
	"GET /api/hosts/{name}/shells/{pane_id}/stream": childToRust,
	"GET /api/search/messages":                      childToRust,
	"GET /api/supervisor":                           childToRust,
	"GET /api/supervisor/approvals":                 childToRust,
	"GET /api/supervisor/assignments":               childToRust,
	"GET /api/supervisor/assignments/{id}":          childToRust,
	"GET /api/supervisor/build-inputs":              childToRust,
	"GET /api/supervisor/cli":                       childToRust,
	"GET /api/supervisor/evidence":                  childToRust,
	"GET /api/supervisor/handoff":                   childToRust,
	"GET /api/supervisor/health":                    childToRust,
	"GET /api/supervisor/herdr-maintenance":         childToRust,
	"GET /api/supervisor/inbox":                     childToRust,
	"GET /api/supervisor/incidents":                 childToRust,
	"GET /api/supervisor/leases":                    childToRust,
	"GET /api/supervisor/maintenance/safety":        childToRust,
	"GET /api/supervisor/persona":                   childToRust,
	"GET /api/supervisor/responder":                 childToRust,
	"GET /api/supervisor/responder/persona":         childToRust,
	"GET /api/supervisor/state":                     childToRust,
	"POST /api/bots/{id}/prompt":                    childToRust,
	"POST /api/pane-authorize":                      childToRust,
	"POST /build-slots/acquire":                     childToRust,
	"POST /build-slots/release":                     childToRust,
	"POST /build-slots/renew":                       childToRust,
	"POST /hook/{provider}":                         childToRust,
	"POST /relay/announce":                          childToRust,
	"POST /relay/kids":                              childToRust,
	"POST /relay/spawn/claim":                       childToRust,
}

func childRuleFor(method, pattern string) childRule {
	if rule, ok := childRules[method+" "+pattern]; ok {
		return rule
	}
	if method != http.MethodGet && strings.HasPrefix(pattern, "/api/") {
		return childRefused
	}
	return childToRust
}

var childAuth atomic.Pointer[auth.ChildAuthenticator]

func SetChildAuthenticator(a auth.ChildAuthenticator) {
	if a == nil {
		childAuth.Store(nil)
		return
	}
	childAuth.Store(&a)
}

func wiredChildAuth() auth.ChildAuthenticator {
	if a := childAuth.Load(); a != nil && (*a).ChildAuthWired() {
		return *a
	}
	return nil
}
