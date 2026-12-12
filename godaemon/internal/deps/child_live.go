package deps

import (
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

var liveChildRoutes = map[string]bool{
	"GET /api/bots/{id}/messages":         true,
	"GET /api/bots/{id}/composer-draft":   true,
	"GET /api/bots/{id}/pending-question": true,
	"POST /api/bots/{id}/prompt":          true,
	"POST /api/pane-authorize":            true,
	"POST /build-slots/acquire":           true,
	"POST /build-slots/renew":             true,
	"POST /build-slots/release":           true,
	"POST /hook/{provider}":               true,
	"POST /relay/announce":                true,
	"POST /relay/kids":                    true,
	"POST /relay/spawn/claim":             true,
	"GET /api/integration-updates":        true,
	"GET /api/models":                     true,
	"GET /api/quota":                      true,
	"GET /api/upstream-updates":           true,
}

func liveChildOpen(method, pattern string, rule childRule) bool {
	return rule == childServed || liveChildRoutes[method+" "+pattern]
}

func liveChildRefused(r *http.Request) bool {
	routeMetaMu.RLock()
	mux := routeMux
	routeMetaMu.RUnlock()
	if mux == nil {
		return false
	}
	_, pattern := mux.Handler(r)
	return childRules[pattern] == childRefused
}

func liveChildMethodMissing(r *http.Request) bool {
	routeMetaMu.RLock()
	mux, pathMux := routeMux, routePathMux
	routeMetaMu.RUnlock()
	if mux == nil {
		return false
	}
	if _, pattern := pathMux.Handler(r); pattern == "" {
		return false
	}
	_, pattern := mux.Handler(r)
	return pattern == ""
}

func liveChildUpstream(up http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !auth.CarriesChildCredentials(r.Header) {
			up.ServeHTTP(w, r)
			return
		}
		d := current.Load()
		if d == nil {
			http.Error(w, `{"error":"unavailable","reason":"not_configured"}`, http.StatusServiceUnavailable)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			up.ServeHTTP(w, r)
			return
		}
		auth.Middleware(resolverFor(*d, wiredChildAuth()))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if liveChildMethodMissing(r) {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if liveChildRefused(r) {
				auth.Require(auth.User)(http.HandlerFunc(liveChildNotWired)).ServeHTTP(w, r)
				return
			}
			liveChildNotWired(w, r)
		})).ServeHTTP(w, r)
	})
}

func liveChildNotWired(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"error":"unavailable","reason":"live_not_wired"}`))
}
