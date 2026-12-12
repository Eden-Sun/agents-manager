package deps_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeGate struct {
	answers []bool
	entered int
	held    int
	onEnter func()
}

func (g *fakeGate) Enter(context.Context) (func(), bool) {
	ok := g.answers[min(g.entered, len(g.answers)-1)]
	g.entered++
	if g.onEnter != nil {
		g.onEnter()
	}
	if !ok {
		return nil, false
	}
	g.held++
	return func() { g.held-- }, true
}

func configureGate(t *testing.T, upstream http.Handler, pool *sql.DB, answers ...bool) *fakeGate {
	t.Helper()
	g := &fakeGate{answers: answers}
	deps.Configure(deps.Deps{DB: pool, UIToken: auth.Fixed(routeToken), Upstream: upstream, Gate: g})
	t.Cleanup(deps.Reset)
	return g
}

var (
	gateHeld   int
	gateProbe  *fakeGate
	handlerRan int
	servedPool *sql.DB
)

func init() {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerRan++
		gateHeld = gateProbe.held
		servedPool = deps.DB()
		w.WriteHeader(http.StatusOK)
	})
	deps.Route("/test/gated", deps.UserOnly, h)
	deps.RouteWrite(http.MethodPost, "/test/gated", "gated", deps.UserOnly, h)
}

func TestAClosedGateSendsTheRequestToRustUntouched(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "gated")
	_, ro := testdb.Fresh(t, "")
	for _, pool := range []*sql.DB{ro, nil} {
		for _, method := range []string{"GET", "POST"} {
			up := &rust{ready: true}
			g := configureGate(t, up, pool, false)
			gateProbe, handlerRan = g, 0
			if w := send(method, "/test/gated", "127.0.0.1"); w.Code != http.StatusTeapot || handlerRan != 0 {
				t.Errorf("%s = %d, handler ran %d times", method, w.Code, handlerRan)
			}
			if got := strings.Join(up.seen, ","); got != method+" /test/gated" {
				t.Errorf("%s: upstream saw %s", method, got)
			}
		}
	}
}

func TestAnOpenGateIsHeldWhileTheHandlerRuns(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "gated")
	_, ro := testdb.Fresh(t, "")
	for _, method := range []string{"GET", "POST"} {
		g := configureGate(t, &rust{ready: true}, ro, true)
		gateProbe, gateHeld = g, 0
		if w := send(method, "/test/gated", "127.0.0.1"); w.Code != http.StatusOK {
			t.Fatalf("%s = %d", method, w.Code)
		}
		if gateHeld == 0 || g.held != 0 {
			t.Errorf("%s: held %d during the handler and %d after", method, gateHeld, g.held)
		}
	}
}

func TestAWriteChecksTheDatabaseAgainAfterProbingRust(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "gated")
	_, ro := testdb.Fresh(t, "")
	up := &rust{ready: true}
	g := configureGate(t, up, ro, true, false)
	gateProbe, handlerRan = g, 0
	if w := send("POST", "/test/gated", "127.0.0.1"); w.Code != http.StatusTeapot || handlerRan != 0 {
		t.Fatalf("= %d, handler ran %d times", w.Code, handlerRan)
	}
	if got := strings.Join(up.seen, ","); got != "GET /api/healthz,POST /test/gated" || g.held != 0 {
		t.Fatalf("upstream saw %s, still held %d", got, g.held)
	}
}

func TestTheHandlerGetsThePoolPublishedBeforeItEntered(t *testing.T) {
	_, first := testdb.Fresh(t, "")
	_, second := testdb.Fresh(t, "")
	g := configureGate(t, &rust{ready: true}, first, true)
	g.onEnter = func() { deps.FollowPool(g, second) }
	gateProbe, servedPool = g, nil
	if w := send("GET", "/test/gated", "127.0.0.1"); w.Code != http.StatusOK || servedPool != second {
		t.Fatalf("= %d, newest pool served: %v", w.Code, servedPool == second)
	}
	deps.FollowPool(&fakeGate{}, first)
	if deps.DB() != second {
		t.Fatal("another gate must not replace the pool")
	}
}

func TestDatabaseReadyFollowsTheGate(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	deps.Reset()
	if !deps.DatabaseReady(r) {
		t.Fatal("without a gate there is nothing to wait for")
	}
	for _, want := range []bool{true, false} {
		g := configureGate(t, &rust{}, nil, want)
		if deps.DatabaseReady(r) != want || g.held != 0 {
			t.Fatalf("gate %v: held %d", want, g.held)
		}
	}
}
