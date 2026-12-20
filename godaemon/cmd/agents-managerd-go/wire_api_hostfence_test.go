package main

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestProjectCreationRefusesMissingHostFence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX absolute project paths (e.g. /tmp/...) are not absolute on Windows")
	}
	c := shadowCore(t, nil)
	fence := c.events.in.HostFence
	t.Cleanup(func() { c.events.in.HostFence = fence })
	deps.Configure(deps.Deps{DB: c.conn, UIToken: auth.Fixed("fake-token"), Upstream: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })})
	t.Cleanup(deps.Reset)
	t.Setenv(deps.P2GroupsEnv, "core")
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/projects", strings.NewReader(`{"path":"/fake/project","host":"fake-remote"}`))
		req.Header.Set("X-AM-Token", "fake-token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
		return w
	}
	if w := send(); w.Code != http.StatusNotFound {
		t.Fatalf("wired unknown host: %d %s", w.Code, w.Body)
	}
	c.events.in.HostFence = nil
	if w := send(); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "events.in.HostFence") {
		t.Fatalf("missing fence: %d %s", w.Code, w.Body)
	}
}
