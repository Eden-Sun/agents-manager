package main

import (
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
)

const shadowStartingBody = `{"error":"starting"}`

func shadowHandler(web fs.FS, ready func() bool) http.Handler {
	reject := shadowReject()
	guard := access.Guard(access.Options{
		ExternalState: func() access.State { return access.Disabled },
		ExtraHosts:    access.ParseHosts(os.Getenv("AM_ALLOWED_HOSTS")),
		Upstream:      reject,
	})
	inner := deps.MarkServed(guard(server.Standalone(web, shadowFallback(reject), func(*http.Request) bool { return true })))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !ready() {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(shadowStartingBody))
			return
		}
		inner.ServeHTTP(w, r)
	})
}

func shadowFallback(upstream http.Handler) http.Handler {
	api := server.APIRouteNotFound(upstream)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.EscapedPath()
		clean := path.Clean("/" + p)
		if p == "/api" || strings.HasPrefix(p, "/api/") || clean == "/api" || strings.HasPrefix(clean, "/api/") {
			if p == "/api" || strings.HasPrefix(p, "/api/") {
				api.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(server.APIRouteNotFoundBody))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET,HEAD")
			w.Header().Set("Content-Length", "0")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		upstream.ServeHTTP(w, r)
	})
}
