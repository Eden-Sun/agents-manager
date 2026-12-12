package schedules_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c7"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/projects"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const readSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/p1', 'p1', '2026-01-01T00:00:00.000Z'), ('p2', '/p2', 'p2', '2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('home', 'p1', 'home', 'claude', 'tok-home-0123456789abcdef01234567', '2026-01-01T00:00:00.000Z'),
  ('away', 'p2', 'away', 'claude', 'tok-away-0123456789abcdef01234567', '2026-01-01T00:00:00.000Z');
INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, created_at, updated_at, code_no) VALUES
  ('s1', 'p1', 'home', 'n', 'p', 'daily', 'UTC', '{"mode":"daily","time":"09:00"}', '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z', 7);`

func TestABotsScheduleReadsStayOnRustWhileTheGroupIsClosed(t *testing.T) {
	dir, ro := testdb.Fresh(t, readSeed)
	hits := 0
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed("ui"), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		hits++
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	get := func(path string, headers ...string) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
		return w.Code
	}
	home := []string{"X-AM-Bot-Id", "home", "X-AM-Bot-Token", "tok-home-0123456789abcdef01234567"}
	away := []string{"X-AM-Bot-Id", "away", "X-AM-Bot-Token", "tok-away-0123456789abcdef01234567"}
	for _, path := range []string{"/api/projects/p1/schedules", "/api/schedules/s1", "/api/schedules/S7", "/api/schedules/s1/history"} {
		t.Setenv(deps.P2GroupsEnv, "ledger")
		hits = 0
		if code := get(path, "X-AM-Token", "ui"); code != http.StatusOK || hits != 0 {
			t.Errorf("closed, user %s = %d hits=%d", path, code, hits)
		}
		if code := get(path, home...); code != http.StatusTeapot || hits != 1 {
			t.Errorf("closed, bot %s = %d hits=%d", path, code, hits)
		}
		t.Setenv(deps.P2GroupsEnv, "schedules")
		hits = 0
		if code := get(path, home...); code != http.StatusOK {
			t.Errorf("open, bot %s = %d", path, code)
		}
		if code := get(path, away...); code != http.StatusForbidden {
			t.Errorf("open, another project's bot %s = %d", path, code)
		}
		if hits != 0 {
			t.Errorf("open, %s reached Rust", path)
		}
	}
}
