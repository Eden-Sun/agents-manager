package main

import (
	"io/fs"
	"net/http"
	"os"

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
	inner := deps.MarkServed(guard(server.New(web, reject, func(*http.Request) bool { return true })))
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
