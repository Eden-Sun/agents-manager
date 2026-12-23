package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestProjectCreationRefusesMissingHostFence(t *testing.T) {
	c := shadowCore(t, nil)
	fence := c.events.in.HostFence
	t.Cleanup(func() { c.events.in.HostFence = fence })
	unhandled := depstest.Live(t, deps.Deps{DB: c.conn, UIToken: auth.Fixed("fake-token")})
	t.Cleanup(func() {
		if seen := unhandled.Seen(); len(seen) != 0 {
			t.Errorf("requests that reached no Go handler: %v", seen)
		}
	})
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
