package schedules_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestScheduleRoutesRespectShareAndParentProjectScope(t *testing.T) {
	seed := readSeed + `
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, parent_bot_id, managed_by) VALUES
 ('shared','p1','shared','claude','fake-shared-token-123456789abcdef','2026-01-01T00:00:00Z',NULL,'user'),
 ('home-child','p2','home-child','claude','fake-home-child-123456789abcdef','2026-01-01T00:00:00Z','home','child'),
 ('away-child','p1','away-child','claude','fake-away-child-123456789abcdef','2026-01-01T00:00:00Z','away','child');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('shared','trusted','/fake/share','2026-01-01T00:00:00Z');`
	dir, ro := testdb.Fresh(t, seed)
	unhandled := depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed("fake-ui")})
	for _, who := range []struct {
		id, token string
		want      int
	}{{"shared", "fake-shared-token-123456789abcdef", 403}, {"home-child", "fake-home-child-123456789abcdef", 200}, {"away-child", "fake-away-child-123456789abcdef", 403}} {
		for _, path := range []string{"/api/projects/p1/schedules", "/api/schedules/s1", "/api/schedules/S7", "/api/schedules/s1/history"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("X-AM-Bot-Id", who.id)
			req.Header.Set("X-AM-Bot-Token", who.token)
			w := httptest.NewRecorder()
			routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
			if w.Code != who.want {
				t.Errorf("%s %s status=%d want=%d", who.id, path, w.Code, who.want)
			}
		}
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Fatalf("requests that reached no Go handler: %v", seen)
	}
}
