package meetingapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMeetingRoutesLimitBots(t *testing.T) {
	_, ro := testdb.Fresh(t, `
 INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','P',CURRENT_TIMESTAMP);
 INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','test-token',CURRENT_TIMESTAMP);`)
	deps.Configure(deps.Deps{DB: ro, Live: true, Upstream: http.NotFoundHandler(), UIToken: auth.Fixed("test-user")})
	t.Cleanup(deps.Reset)
	h := routes.Handler(http.NotFoundHandler())
	n := 0
	for _, r := range deps.RouteTable() {
		if !strings.Contains(r.Pattern, "/meeting") {
			continue
		}
		n++
		want := 403
		if r.Pattern == "/api/bots/{id}/meeting" || r.Method == "PUT" && (r.Pattern == "/api/bots/{id}/meeting/upcoming" || r.Pattern == "/api/bots/{id}/meeting/slides") {
			want = 503
		} else if auth.BotRoutePolicy(r.Method, r.Pattern) != "user_only" || r.Access != deps.UserOnly {
			t.Fatal(r)
		}
		req := httptest.NewRequest(r.Method, strings.ReplaceAll(r.Pattern, "{id}", "b"), nil)
		req.Header.Set("X-AM-Bot-Id", "b")
		req.Header.Set("X-AM-Bot-Token", "test-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("%s %s = %d", r.Method, r.Pattern, w.Code)
		}
	}
	if n != 19 {
		t.Fatalf("got %d routes", n)
	}
}
