package c4

import (
	"database/sql"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const (
	uiToken   = "ui-token-for-c4-tests-0123456789abcdef"
	tokenA    = "bot-token-a-0123456789abcdef0123456"
	tokenChld = "bot-token-child-0123456789abcdef012"
	tokenExp  = "bot-token-expert-0123456789abcdef01"
)

const seedRows = `
INSERT INTO projects (id, path, label, created_at, mode) VALUES
  ('p1', '/tmp/p1', 'p1', '2026-01-01T00:00:00Z', 'parent_child'),
  ('p2', '/tmp/p2', 'p2', '2026-01-01T00:00:00Z', 'expert'),
  ('p3', '/tmp/p3', 'p3', '2026-01-01T00:00:00Z', 'parent_child');
UPDATE projects SET deleted_at = '2026-01-02T00:00:00Z' WHERE id = 'p3';
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, parent_bot_id) VALUES
  ('bot-a', 'p1', 'a', 'claude', '%s', '2026-01-01T00:00:00Z', 'user', NULL),
  ('bot-child', 'p1', 'c', 'claude', '%s', '2026-01-01T00:00:00Z', 'user', 'bot-a'),
  ('bot-exp', 'p2', 'e', 'claude', '%s', '2026-01-01T00:00:00Z', 'user', NULL),
  ('bot-old', 'p1', 'o', 'claude', 'bot-token-old-0123456789abcdef0123', '2026-01-01T00:00:00Z', 'user', NULL),
  ('bot-c', 'p1', 'x', 'claude', 'bot-token-cc-0123456789abcdef01234', '2026-01-01T00:00:00Z', 'user', NULL),
  ('bot-gone', 'p1', 'g', 'claude', 'bot-token-gone-0123456789abcdef01', '2026-01-01T00:00:00Z', 'user', NULL);
UPDATE bots SET deleted_at = '2026-01-02T00:00:00Z' WHERE id IN ('bot-old', 'bot-gone');
INSERT INTO bot_update_restart (bot_id, requested_at) VALUES
  ('bot-c', '2026-01-03T00:00:00Z'),
  ('bot-a', '2026-01-02T00:00:00Z'),
  ('bot-old', '2026-01-01T00:00:00Z');
`

func openSeeded(t *testing.T, rows string) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	fresh, err := os.ReadFile("../../schemaguard/fresh.sql")
	if err != nil {
		t.Fatal(err)
	}
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	rw.SetMaxOpenConns(1)
	seed := fmt.Sprintf("PRAGMA user_version = %d;\n", schemaguard.PinnedVersion) + fmt.Sprintf(seedRows, tokenA, tokenChld, tokenExp) + rows
	if _, err := rw.Exec(string(fresh) + seed); err != nil {
		t.Fatal(err)
	}
	rw.Close()
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return ro
}

func chain(t *testing.T, d *sql.DB) http.Handler {
	t.Helper()
	depstest.Live(t, deps.Deps{DB: d, UIToken: auth.Fixed(uiToken)})
	t.Cleanup(deps.Reset)
	return routes.Handler(http.NotFoundHandler())
}

func do(h http.Handler, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func asUser() map[string]string { return map[string]string{"X-AM-Token": uiToken} }

func asBot(id, token string) map[string]string {
	return map[string]string{"X-AM-Bot-Id": id, "X-AM-Bot-Token": token}
}

func TestUpdateRestartListsLiveBotsInRequestOrderAndIsUserOnly(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/bots/update-restart", asUser())
	if rec.Code != http.StatusOK || rec.Body.String() != `{"bot_ids":["bot-a","bot-c"]}` {
		t.Fatalf("user status = %d body = %s", rec.Code, rec.Body.String())
	}
	rec = do(h, "/api/bots/update-restart", asBot("bot-a", tokenA))
	if rec.Code != http.StatusForbidden || rec.Body.String() != `{"error":"forbidden","reason":"user_only"}` {
		t.Fatalf("bot status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateRestartEmptyIsAnEmptyArray(t *testing.T) {
	h := chain(t, openSeeded(t, "DELETE FROM bot_update_restart;"))
	if rec := do(h, "/api/bots/update-restart", asUser()); rec.Body.String() != `{"bot_ids":[]}` {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestSpawnAuthorityAllowsATopLevelBotInAParentChildProject(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/spawn-authority", asBot("bot-a", tokenA))
	if rec.Code != http.StatusOK || rec.Body.String() != `{"allowed":true}` {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestSpawnAuthorityRefusesChildBots(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/spawn-authority", asBot("bot-child", tokenChld))
	if rec.Code != http.StatusForbidden || rec.Body.String() != `{"error":"forbidden","reason":"child_cannot_spawn"}` {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestSpawnAuthorityRefusesExpertProjectsWithTheGuidance(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/spawn-authority", asBot("bot-exp", tokenExp))
	want := `{"error":"forbidden","message":"專家模式沒有 child：用 agm peers 找同專案的頂層執行者／顧問，以 herdr agent prompt bot:<id> --expect-result 派工；管理者缺人手用 agm hire 增聘執行者。","reason":"expert_no_child"}`
	if rec.Code != http.StatusForbidden || rec.Body.String() != want {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestSpawnAuthorityIsNotForUsers(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/spawn-authority", asUser())
	if rec.Code != http.StatusForbidden || rec.Body.String() != `{"error":"forbidden"}` {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestScratchpadRoutesAreGoneForUsersAndOwnBotScopedForBots(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	for _, path := range []string{"/api/bots/bot-a/scratchpad", "/api/bots/bot-a/scratchpad/file"} {
		rec := do(h, path, asUser())
		if rec.Code != http.StatusNotFound || rec.Body.String() != `{"error":"not_found","what":"scratchpad"}` {
			t.Errorf("%s user = %d body = %s", path, rec.Code, rec.Body.String())
		}
		rec = do(h, path, asBot("bot-a", tokenA))
		if rec.Code != http.StatusNotFound || rec.Body.String() != `{"error":"not_found","what":"scratchpad"}` {
			t.Errorf("%s own bot = %d body = %s", path, rec.Code, rec.Body.String())
		}
	}
	rec := do(h, "/api/bots/bot-exp/scratchpad", asBot("bot-a", tokenA))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"bot_resource_scope"`) {
		t.Errorf("other bot scratchpad = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestUnauthenticatedIsRejected(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	for _, path := range []string{"/api/bots/update-restart", "/api/spawn-authority", "/api/bots/bot-a/scratchpad"} {
		if rec := do(h, path, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials = %d", path, rec.Code)
		}
	}
}

func TestUnboundDatabaseFailsClosed(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	deps.Reset()
	rec := do(h, "/api/bots/update-restart", asUser())
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"unavailable"`) {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestProxiedBotRoutesFallThrough(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	for _, path := range []string{"/api/bots/bot-a/preview", "/api/bots/bot-a/share", "/api/bots/bot-a/api-usage", "/api/bots/bot-a/base-snapshot", "/api/bots/bot-a/turns/t1/api-timeline", "/api/attachments/x"} {
		if rec := do(h, path, asUser()); rec.Code != http.StatusNotFound {
			t.Errorf("%s should reach the fallback, got %d", path, rec.Code)
		}
	}
}
