package deps_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type frontgateGate struct {
	onEnter func()
}

func (g *frontgateGate) Enter(context.Context) (func(), bool) {
	if g.onEnter != nil {
		g.onEnter()
	}
	return func() {}, true
}

var frontgateBotRuns int

func init() {
	deps.Route("/api/identity-prefs", deps.UserAndBot, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		frontgateBotRuns++
		w.WriteHeader(http.StatusOK)
	}))
}

func frontgateDB(t *testing.T, token string) *sql.DB {
	t.Helper()
	_, conn := testdb.Fresh(t, fmt.Sprintf(`INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/w','p','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','%s','t');`, token))
	return conn
}

func frontgateBot(token string) int {
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7791/api/identity-prefs", nil)
	r.Host = "127.0.0.1:7791"
	r.Header.Set("X-AM-Bot-Id", "b1")
	r.Header.Set("X-AM-Bot-Token", token)
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w.Code
}

func TestAfterTheGateSwapsTheIdentityCheckUsesTheNewestPool(t *testing.T) {
	old := frontgateDB(t, "tok-old")
	fresh := frontgateDB(t, "tok-new")
	g := &frontgateGate{}
	deps.Configure(deps.Deps{DB: old, UIToken: auth.Fixed(routeToken), Upstream: &rust{ready: true}, Gate: g})
	t.Cleanup(deps.Reset)
	frontgateBotRuns = 0

	g.onEnter = func() { deps.FollowPool(g, fresh) }
	if code := frontgateBot("tok-new"); code != http.StatusOK || frontgateBotRuns != 1 {
		t.Fatalf("the new credential must pass once the file was swapped at the gate: got %d, handler ran %d times", code, frontgateBotRuns)
	}
	g.onEnter = nil
	if code := frontgateBot("tok-old"); code == http.StatusOK || frontgateBotRuns != 1 {
		t.Fatalf("the old credential must be refused after the swap: got %d, handler ran %d times", code, frontgateBotRuns)
	}
}

var noVerdictRuns int

func init() {
	deps.Route("/test/no-bot-verdict", deps.UserAndBot, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		noVerdictRuns++
		w.WriteHeader(http.StatusOK)
	}))
}

func TestARouteWithoutAPolicyTableRowRefusesABot(t *testing.T) {
	deps.Configure(deps.Deps{DB: frontgateDB(t, "tok"), UIToken: auth.Fixed(routeToken), Upstream: &rust{ready: true}, Gate: &frontgateGate{}})
	t.Cleanup(deps.Reset)
	noVerdictRuns = 0
	send := func(set func(http.Header)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7791/test/no-bot-verdict", nil)
		r.Host = "127.0.0.1:7791"
		set(r.Header)
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
		return w
	}
	bot := send(func(h http.Header) {
		h.Set("X-AM-Bot-Id", "b1")
		h.Set("X-AM-Bot-Token", "tok")
	})
	if bot.Code != http.StatusForbidden || noVerdictRuns != 0 {
		t.Fatalf("a bot on a route with no verdict: got %d %s, handler ran %d times; want 403 and no run", bot.Code, bot.Body, noVerdictRuns)
	}
	if user := send(func(h http.Header) { h.Set("X-AM-Token", routeToken) }); user.Code != http.StatusOK || noVerdictRuns != 1 {
		t.Fatalf("the user on the same route: got %d %s, handler ran %d times; want 200 and one run", user.Code, user.Body, noVerdictRuns)
	}
}
