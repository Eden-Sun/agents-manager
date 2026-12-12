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
	deps.Route("/test/frontgate-bot", deps.UserAndBot, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7791/test/frontgate-bot", nil)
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
