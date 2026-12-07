package projects

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type Deps struct {
	DB       *sql.DB
	UIToken  string
	Upstream http.Handler
}

var deps atomic.Pointer[Deps]

func Configure(d Deps) {
	deps.Store(&d)
}

type endpoint func(d Deps, w http.ResponseWriter, r *http.Request) *apiError

type access int

const (
	userOnly access = iota
	userOrProxiedBot
)

type apiError struct {
	status int
	body   any
}

func (e *apiError) write(w http.ResponseWriter) {
	writeJSON(w, e.status, e.body)
}

func dbError(err error) *apiError {
	return &apiError{status: http.StatusBadGateway, body: map[string]any{"error": "upstream", "message": err.Error()}}
}

func notFound(what string) *apiError {
	return &apiError{status: http.StatusNotFound, body: map[string]any{"error": "not_found", "what": what}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func register(pattern string, a access, ep endpoint) {
	routes.Register(http.MethodGet, pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := deps.Load()
		if d == nil || d.DB == nil || d.Upstream == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "unavailable", "reason": "projects_not_configured"})
			return
		}
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if e := ep(*d, w, r); e != nil {
				e.write(w)
			}
		})
		guard(a, *d, inner).ServeHTTP(w, r)
	}))
}

func guard(a access, d Deps, inner http.Handler) http.Handler {
	var gated http.Handler
	if a == userOnly {
		gated = auth.Require(auth.User)(inner)
	} else {
		gated = auth.Require(auth.User, auth.Bot)(botToRust(d.Upstream, inner))
	}
	return auth.Middleware(auth.Resolver{DB: d.DB, UIToken: d.UIToken})(gated)
}

func botToRust(upstream, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := auth.FromContext(r.Context()); ok && p.Kind == auth.Bot {
			upstream.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
