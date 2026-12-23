package c2

import (
	"database/sql"
	"fmt"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/prefs"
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
	uiToken  = "ui-token-for-c2-tests-0123456789abcdef"
	botToken = "bot-token-c2-0123456789abcdef0123"
)

const defaultRows = `
INSERT INTO identity_prefs (host, kind, identity, disabled, updated_at, agy_kickstart_disabled) VALUES
  ('local', 'claude', 'cc0', 1, '2026-01-01T00:00:00Z', 0),
  ('local', 'agy', 'ag1', 0, '2026-01-01T00:00:00Z', 1),
  ('m4p', 'agy', 'ag0', 1, '2026-01-01T00:00:00Z', 1),
  ('local', 'codex', 'co0', 1, '2026-01-01T00:00:00Z', 0);
INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES
  ('m4p', 'grok', 1, '2026-01-01T00:00:00Z'),
  ('local', 'agy', 1, '2026-01-01T00:00:00Z'),
  ('local', 'codex', 0, '2026-01-01T00:00:00Z');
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
	seed := fmt.Sprintf(`
PRAGMA user_version = %d;
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-a', 'p1', 'a', 'claude', '%s', '2026-01-01T00:00:00Z');
`, schemaguard.PinnedVersion, botToken)
	if _, err := rw.Exec(string(fresh) + seed + rows); err != nil {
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

var (
	asUser = map[string]string{"X-AM-Token": uiToken}
	asBot  = map[string]string{"X-AM-Bot-Id": "bot-a", "X-AM-Bot-Token": botToken}
)

func TestCapabilitiesAnswersUserAndBotWithTheStaticList(t *testing.T) {
	h := chain(t, openSeeded(t, defaultRows))
	want := `{"capabilities":["resume_native_start","herdr_maintenance","service_principals","swap_restart_window"]}`
	for _, hdr := range []map[string]string{asUser, asBot} {
		rec := do(h, "/api/capabilities", hdr)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
	}
}

func TestModelModeIsUserOnlyAndReportsDeprecated(t *testing.T) {
	h := chain(t, openSeeded(t, defaultRows))
	rec := do(h, "/api/model-mode", asUser)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"deprecated":true,"effective":false,"message":"全域模型用法模式已廢棄，不再生效。"}` {
		t.Fatalf("user status = %d body = %s", rec.Code, rec.Body.String())
	}
	rec = do(h, "/api/model-mode", asBot)
	if rec.Code != http.StatusForbidden || rec.Body.String() != `{"error":"forbidden","reason":"user_only"}` {
		t.Fatalf("bot status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestIdentityPrefsListsDisabledIdentitiesAndAgyKickstartOptOuts(t *testing.T) {
	h := chain(t, openSeeded(t, defaultRows))
	want := `{"disabled":[{"host":"local","kind":"claude","identity":"cc0"},{"host":"local","kind":"codex","identity":"co0"},{"host":"m4p","kind":"agy","identity":"ag0"}],"agy_kickstart_disabled":[{"host":"local","identity":"ag1"},{"host":"m4p","identity":"ag0"}]}`
	for _, hdr := range []map[string]string{asUser, asBot} {
		rec := do(h, "/api/identity-prefs", hdr)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
	}
}

func TestKindPrefsListsOnlyDisabledKindsPerHost(t *testing.T) {
	h := chain(t, openSeeded(t, defaultRows))
	rec := do(h, "/api/kind-prefs", asBot)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"disabled":[{"host":"local","kind":"agy"},{"host":"m4p","kind":"grok"}]}` {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestEmptyTablesReturnEmptyArraysNotNull(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	if rec := do(h, "/api/kind-prefs", asUser); rec.Body.String() != `{"disabled":[]}` {
		t.Fatalf("kind body = %s", rec.Body.String())
	}
	if rec := do(h, "/api/identity-prefs", asUser); rec.Body.String() != `{"disabled":[],"agy_kickstart_disabled":[]}` {
		t.Fatalf("identity body = %s", rec.Body.String())
	}
}

func TestUnauthenticatedIsRejectedBeforeAnyQuery(t *testing.T) {
	h := chain(t, openSeeded(t, defaultRows))
	for _, path := range []string{"/api/capabilities", "/api/model-mode", "/api/identity-prefs", "/api/kind-prefs"} {
		if rec := do(h, path, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials = %d", path, rec.Code)
		}
	}
}

func TestUnboundDatabaseFailsClosedWithServiceUnavailable(t *testing.T) {
	h := chain(t, openSeeded(t, defaultRows))
	deps.Reset()
	rec := do(h, "/api/kind-prefs", asUser)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"unavailable"`) {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestPortedRoutesDoNotCaptureTheProxiedOnes(t *testing.T) {
	h := chain(t, openSeeded(t, defaultRows))
	for _, path := range []string{"/api/judge/settings", "/api/judge/shadow", "/api/push/settings", "/api/push/subscriptions", "/api/settings/time-zone", "/api/settings/auto-update", "/api/claude-api/cap", "/api/claude-api/settings", "/api/openai-api/settings"} {
		if rec := do(h, path, asUser); rec.Code != http.StatusNotFound {
			t.Errorf("%s should reach the fallback, got %d", path, rec.Code)
		}
	}
}
