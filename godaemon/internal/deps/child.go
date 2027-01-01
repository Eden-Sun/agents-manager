package deps

import (
	"net/http"
	"path"
	"strings"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

type childRule int

const (
	childToRust childRule = iota
	childServed
	childRefused
	childRoleRequired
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
	"GET /api/relay-requests/{id}/reply":     childServed,
	"POST /api/relay-requests/{id}/withdraw": childRefused,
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
	"GET /api/bots/{id}/meeting/upcoming":             childRefused,
	"GET /api/bots/{id}/outbox":                       childRefused,
	"GET /api/bots/{id}/outbox/expired":               childRefused,
	"GET /api/bots/{id}/outbox/file":                  childRefused,
	"POST /api/bots/{id}/outbox/ticket":               childRefused,
	"POST /api/bots/{id}/outbox/file-page":            childRefused,
	"GET /api/outbox-ticket/{ticket}/{name}":          childRefused,
	"GET /api/bots/{id}/share":                        childRefused,
	"GET /api/bots/{id}/turns/{turn_id}/api-timeline": childRefused,
	"GET /api/build-slots":                            childRefused,
	"GET /api/codex/stop-hook":                        childRefused,
	"GET /api/deploy/status":                          childRefused,
	"GET /api/deploy/whats-new":                       childRefused,
	"GET /api/drafts":                                 childRefused,
	"GET /api/fs/dirs":                                childRefused,
	"GET /api/hosts/{name}/baseline/backups":          childRefused,
	"GET /api/hosts/{name}/baseline/plan":             childRefused,
	"GET /api/hosts/lost-bots":                        childRefused,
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
	"GET /api/settings/meeting":                       childRefused,
	"GET /api/settings/auto-update":                   childRefused,
	"GET /api/settings/dangerous-rm":                  childRefused,
	"GET /api/settings/external-access":               childRefused,
	"GET /api/settings/turbo":                         childRefused,
	"GET /api/spawn-authority":                        childRefused,
	"GET /api/translate-records":                      childRefused,
	"GET /api/windows/background":                     childRefused,

	"GET /api/bots/{id}/composer-draft":             childToRust,
	"GET /api/bots/{id}/messages":                   childToRust,
	"GET /api/bots/{id}/pending-question":           childToRust,
	"GET /api/hosts/{name}/shells/{pane_id}/stream": childToRust,
	"GET /api/search/messages":                      childRoleRequired,
	"GET /api/supervisor":                           childRoleRequired,
	"GET /api/supervisor/approvals":                 childRoleRequired,
	"GET /api/supervisor/assignments":               childRoleRequired,
	"GET /api/supervisor/assignments/{id}":          childRoleRequired,
	"GET /api/supervisor/build-inputs":              childRoleRequired,
	"GET /api/supervisor/cli":                       childRoleRequired,
	"GET /api/supervisor/evidence":                  childRoleRequired,
	"GET /api/supervisor/handoff":                   childRoleRequired,
	"GET /api/supervisor/health":                    childRoleRequired,
	"GET /api/supervisor/herdr-maintenance":         childRoleRequired,
	"GET /api/supervisor/inbox":                     childRoleRequired,
	"GET /api/supervisor/incidents":                 childRoleRequired,
	"GET /api/supervisor/leases":                    childRoleRequired,
	"GET /api/supervisor/maintenance/safety":        childRoleRequired,
	"GET /api/supervisor/persona":                   childRoleRequired,
	"GET /api/supervisor/responder":                 childRoleRequired,
	"GET /api/supervisor/responder/persona":         childRoleRequired,
	"GET /api/supervisor/state":                     childRoleRequired,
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

func (c childRule) String() string {
	switch c {
	case childToRust:
		return "to_rust"
	case childServed:
		return "served"
	case childRefused:
		return "refused"
	case childRoleRequired:
		return "role_required"
	}
	return "unknown"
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

var childForwardRoutes = func() *http.ServeMux {
	mux := http.NewServeMux()
	for route := range childRules {
		mux.Handle(route, http.NotFoundHandler())
	}
	return mux
}()

type childForwardGuard struct{ http.Handler }

type forwardPathProvider interface {
	ForwardPath(*http.Request) string
}

func forwardPath(upstream http.Handler, r *http.Request) string {
	if p, ok := upstream.(forwardPathProvider); ok {
		return p.ForwardPath(r)
	}
	return r.URL.Path
}

func ProtectChildRoleReads(upstream http.Handler) http.Handler {
	if _, ok := upstream.(childForwardGuard); ok {
		return upstream
	}
	return childForwardGuard{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.CarriesChildCredentials(r.Header) {
			target := forwardPath(upstream, r)
			route := *r.URL
			route.Path, route.RawPath = path.Clean("/"+strings.TrimLeft(target, "/")), ""
			lookup := *r
			lookup.URL = &route
			if lookup.Method == http.MethodHead {
				lookup.Method = http.MethodGet
			}
			_, pattern := childForwardRoutes.Handler(&lookup)
			switch {
			case childRules[pattern] == childRoleRequired:
				refuseChildWithoutRole(w, r, current.Load(), wiredChildAuth())
				return
			case pattern == "" || childRules[pattern] != childToRust || route.Path != target ||
				strings.Contains(target, "%") || strings.Contains(strings.ToLower(r.URL.RawPath), "%2f"):
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"child_scope_denied"}`))
				return
			}
		}
		upstream.ServeHTTP(w, r)
	})}
}

func refuseChildWithoutRole(w http.ResponseWriter, r *http.Request, d *Deps, child auth.ChildAuthenticator) {
	if d == nil {
		auth.WriteRejection(w, &auth.Rejection{Status: http.StatusServiceUnavailable})
		return
	}
	p, rejection := resolverFor(*d, child).Resolve(r)
	if rejection == nil {
		rejection = auth.AGMRoleRequired(p.ChildID)
	}
	auth.WriteRejection(w, rejection)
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
