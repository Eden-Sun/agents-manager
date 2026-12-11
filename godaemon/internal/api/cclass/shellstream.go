package cclass

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const shellStreamPattern = "/api/hosts/{name}/shells/{pane_id}/stream"

func init() {
	deps.RouteGroup(shellStreamPattern, group, deps.SelfAuthenticated, http.HandlerFunc(shellStream))
}

func shellStream(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if rt == nil || rt.Stream == nil {
		deps.Proxy(w, r)
		return
	}
	rt.Stream.ServeHTTP(w, r)
}

func wakeStream(rt *Runtime, host, paneID string) {
	if rt.ShellWake != nil {
		rt.ShellWake(host, paneID)
	}
}
