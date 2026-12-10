package main

import (
	"io/fs"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/server"
)

const (
	shadowUnwiredBody  = `{"error":"unavailable","reason":"shadow_unwired"}`
	shadowStartingBody = `{"error":"starting"}`
)

func shadowReject() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(shadowUnwiredBody))
	})
}

func shadowHandler(web fs.FS, ready func() bool) http.Handler {
	reject := shadowReject()
	opts := access.FromEnv(func() access.State { return access.Disabled }, reject)
	inner := access.Guard(opts)(server.Isolated(web, reject))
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
