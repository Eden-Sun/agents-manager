package deps_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func init() {
	deps.RouteGroup("/api/state", "m20state", deps.UserAndBot, served)
	deps.RouteGroup("/api/bots/{id}/messages", "m20state", deps.UserAndBot, served)
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/prompt", "m20relay", deps.UserAndBot, served)
	deps.RouteGroup("/test/m20read", "m20read", deps.UserAndBot, served)
	deps.RouteWrite(http.MethodPost, "/test/m20write", "m20write", deps.UserAndBot, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m20WriteRan.Add(1)
		_, _ = w.Write([]byte("go-wrote"))
	}))
}

var m20WriteRan atomic.Int32

type m20ChildAuth struct{}

func (m20ChildAuth) ChildAuthWired() bool { return true }

func (m20ChildAuth) AuthenticateChild(_ context.Context, spawnID, token string) (string, string, int) {
	if spawnID == "sp1" && token == "ctok" {
		return "kid1", "b1", 0
	}
	return "", "", http.StatusUnauthorized
}

type m20Rust struct {
	seen   []string
	bodies []string
}

func (u *m20Rust) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.seen = append(u.seen, r.Method+" "+r.URL.Path)
	u.bodies = append(u.bodies, string(body))
	if r.URL.Path == "/api/healthz" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	w.WriteHeader(http.StatusTeapot)
}

func m20Configure(t *testing.T, up http.Handler, gate deps.Gate) {
	t.Helper()
	_, ro := testdb.Fresh(t, "")
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(routeToken), Upstream: up, Gate: gate})
	deps.SetChildAuthenticator(m20ChildAuth{})
	t.Cleanup(func() {
		deps.SetChildAuthenticator(nil)
		deps.Reset()
	})
}

func m20SendChild(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1"
	r.Header.Set("X-AM-Child-Spawn-Id", "sp1")
	r.Header.Set("X-AM-Child-Token", "ctok")
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func TestAChildOnAServedRouteIsAnsweredByGoWhenListedAndTheGatePasses(t *testing.T) {
	t.Setenv(deps.ReadRoutesEnv, "/api/state")
	t.Setenv(deps.P2GroupsEnv, "m20relay")
	up := &m20Rust{}
	m20Configure(t, up, &fakeGate{answers: []bool{true, true, true}})

	if w := m20SendChild(http.MethodGet, "/api/state", ""); w.Code != 200 {
		t.Fatalf("listed child read = %d %s", w.Code, w.Body)
	}
	if len(up.seen) != 0 {
		t.Fatalf("Rust saw %v, want the child read answered by Go", up.seen)
	}
}

func TestAChildIsForwardedWhenTheRouteIsNotListed(t *testing.T) {
	t.Setenv(deps.ReadRoutesEnv, "/test/read")
	up := &m20Rust{}
	m20Configure(t, up, &fakeGate{answers: []bool{true}})

	w := m20SendChild(http.MethodGet, "/api/bots/kid1/messages", "payload")
	if w.Code != http.StatusTeapot || len(up.seen) != 1 || up.seen[0] != "GET /api/bots/kid1/messages" || up.bodies[0] != "payload" {
		t.Fatalf("unlisted child read = %d seen=%v bodies=%q", w.Code, up.seen, up.bodies)
	}
}

func TestAChildIsForwardedWhenTheGateIsClosed(t *testing.T) {
	t.Setenv(deps.ReadRoutesEnv, "/api/bots/{id}/messages")
	t.Setenv(deps.P2GroupsEnv, "m20relay")
	up := &m20Rust{}
	m20Configure(t, up, &fakeGate{answers: []bool{false, false}})

	w := m20SendChild(http.MethodGet, "/api/bots/kid1/messages", "payload")
	if w.Code != http.StatusTeapot || len(up.seen) != 1 || up.bodies[0] != "payload" {
		t.Fatalf("gate-closed child read = %d seen=%v bodies=%q", w.Code, up.seen, up.bodies)
	}
	w = m20SendChild(http.MethodPost, "/api/bots/b1/prompt", "payload")
	if w.Code != http.StatusTeapot {
		t.Fatalf("gate-closed child write = %d %s", w.Code, w.Body)
	}
	if len(up.seen) != 2 || up.seen[1] != "POST /api/bots/b1/prompt" || up.bodies[1] != "payload" {
		t.Fatalf("Rust saw %v bodies=%q, want the write body untouched", up.seen, up.bodies)
	}
}

func TestAChildIsForwardedWhenNeitherListedNorThroughTheGate(t *testing.T) {
	t.Setenv(deps.ReadRoutesEnv, "/test/read")
	up := &m20Rust{}
	m20Configure(t, up, &fakeGate{answers: []bool{false}})

	w := m20SendChild(http.MethodGet, "/api/bots/kid1/messages", "payload")
	if w.Code != http.StatusTeapot || len(up.seen) != 1 || up.bodies[0] != "payload" {
		t.Fatalf("both-fail child read = %d seen=%v bodies=%q", w.Code, up.seen, up.bodies)
	}
}

func TestALocalChildRouteDoesNotForwardWhenTheDatabaseGateIsClosed(t *testing.T) {
	t.Setenv(deps.ReadRoutesEnv, "/api/state")
	up := &m20Rust{}
	m20Configure(t, up, &fakeGate{answers: []bool{false}})
	w := m20SendChild(http.MethodGet, "/api/state", "")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "child_scope_denied") || len(up.seen) != 0 {
		t.Fatalf("gate-closed local read = %d %s, upstream saw %v", w.Code, w.Body, up.seen)
	}
}
