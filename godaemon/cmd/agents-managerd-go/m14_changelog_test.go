package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestShadowChangelogUsesOnlyTheDenyPortForTheFeedAndFallback(t *testing.T) {
	c := shadowCore(t, nil)
	p2Setup(t)
	t.Setenv(deps.P2GroupsEnv, "updates-read")
	before := c.deny.CallsFor("api http")
	r := httptest.NewRequest(http.MethodGet, "/api/changelog?kind=agy&to=1.5.0", nil)
	r.Header.Set("X-AM-Token", p2Token)
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	if got := c.deny.CallsFor("api http") - before; got != 3 || w.Code != 200 || !strings.Contains(w.Body.String(), `"found":false`) || !strings.Contains(w.Body.String(), "備援也失敗") {
		t.Fatalf("refusals %d, status %d: %s", got, w.Code, w.Body)
	}
}
