package deps

import (
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

var liveChildReads = map[string]bool{
	"GET /api/integration-updates": true,
	"GET /api/models":              true,
	"GET /api/quota":               true,
	"GET /api/upstream-updates":    true,
}

func liveChildOpen(method, pattern string, rule childRule) bool {
	return rule == childServed || liveChildReads[method+" "+pattern]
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
			liveChildNotWired(w, r)
		})).ServeHTTP(w, r)
	})
}

func liveChildNotWired(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"error":"unavailable","reason":"live_not_wired"}`))
}
