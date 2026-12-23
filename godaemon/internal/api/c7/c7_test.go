package c7

import (
	"database/sql"
	"encoding/json"
	"fmt"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/drafts"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const (
	uiToken  = "ui-token-for-c7-tests-0123456789abcdef"
	botToken = "bot-token-c7-0123456789abcdef0123456"
)

const seedRows = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1', 'p1', 'bot1', 'claude', '%s', '2026-01-01T00:00:00Z');
INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES
  ('bot:b1', 'hello', 3, '2026-01-02T00:00:00Z'),
  ('group:p1', '', 1, '2026-01-01T00:00:00Z'),
  ('shell:local/w1:p1', 'ls', 2, '2026-01-03T00:00:00Z');
INSERT INTO intents (id, kind, subject_id, host, payload_json, status, attempts, created_at, updated_at, expires_at) VALUES
  ('i1', 'restart', 'b1', 'local', '{"resume":true}', 'pending', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-02-01T00:00:00Z'),
  ('i2', 'restart', 'b2', 'local', '{}', 'done', 1, '2026-01-02T00:00:00Z', '2026-01-02T00:00:00Z', '2026-02-01T00:00:00Z');
INSERT INTO panes (pane_id, host, kind, project_id, cwd, listen_ports, last_output_at, first_seen, last_seen, owned_by, scratch)
  VALUES ('w1:p1', 'local', 'service', 'p1', '/a', '8080', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'bot', 0);
INSERT INTO panes (pane_id, host, kind, cwd, last_output_at, first_seen, last_seen, owned_by, scratch)
  VALUES ('w2:p1', 'local', 'shell', '/b', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'none', 1);
INSERT INTO pane_aliases (key, alias, updated_at) VALUES ('["local","/a",["port",8080]]', 'api', '2026-01-01T00:00:00Z');
INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, enabled, generation, notify, code_no, created_at, updated_at)
  VALUES ('sch1', 'p1', 'b1', 'nightly', 'run it', 'daily', 'UTC', '{"mode":"daily","time":"09:00"}', 1, 1, 'failure', 7, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, enabled, generation, notify, code_no, created_at, updated_at, deleted_at)
  VALUES ('sch-gone', 'p1', 'b1', 'gone', 'x', 'daily', 'UTC', '{}', 1, 1, 'failure', 8, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-05T00:00:00Z');
INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, status, attempt_no, created_at, updated_at)
  VALUES ('occ-1', 'sch1', 'scheduled', '2026-01-02T09:00:00Z', 1, 'b1', 'run it', 'done', 1, '2026-01-02T09:00:00Z', '2026-01-02T09:00:05Z');
INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, status, attempt_no, created_at, updated_at)
  VALUES ('occ-2', 'sch1', 'scheduled', '2026-01-03T09:00:00Z', 1, 'b1', 'run it', 'pending', 1, '2026-01-03T09:00:00Z', '2026-01-03T09:00:00Z');
`

func openSeeded(t *testing.T, extra string) *sql.DB {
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
	seed := fmt.Sprintf("PRAGMA user_version = %d;\n", schemaguard.PinnedVersion) + fmt.Sprintf(seedRows, botToken) + extra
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

func asBot() map[string]string {
	return map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": botToken}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body is not JSON: %v\n%s", err, rec.Body.String())
	}
	return m
}

func TestDraftsListNonEmptySortedAndUserOnly(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/drafts", asUser())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	drafts := decode(t, rec)["drafts"].([]any)
	keys := []any{}
	for _, d := range drafts {
		keys = append(keys, d.(map[string]any)["key"])
	}
	if !reflect.DeepEqual(keys, []any{"bot:b1", "shell:local/w1:p1"}) {
		t.Fatalf("keys = %v", keys)
	}
	if rec := do(h, "/api/drafts", asBot()); rec.Code != http.StatusForbidden || rec.Body.String() != `{"error":"forbidden","reason":"user_only"}` {
		t.Fatalf("bot status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestIntentsNewestFirstAndUserOnly(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/intents", asUser())
	list := decode(t, rec)["intents"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["id"] != "i2" {
		t.Fatalf("intents = %v", list)
	}
	first := list[0].(map[string]any)
	if first["payload_json"] != "{}" || first["step"] != nil || first["owner_boot"] != nil {
		t.Fatalf("intent = %#v", first)
	}
	if rec := do(h, "/api/intents", asBot()); rec.Code != http.StatusForbidden {
		t.Fatalf("bot status = %d", rec.Code)
	}
}

func TestIntentsEmptyIsArray(t *testing.T) {
	h := chain(t, openSeeded(t, "DELETE FROM intents;"))
	if rec := do(h, "/api/intents", asUser()); rec.Body.String() != `{"intents":[]}` {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestPanesAllAndUnownedWithAliasAndReadOnly(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	all := decode(t, do(h, "/api/panes", asUser()))["panes"].([]any)
	if len(all) != 2 {
		t.Fatalf("all = %d", len(all))
	}
	svc := all[0].(map[string]any)
	if svc["pane_id"] != "w1:p1" || svc["alias"] != "api" || svc["read_only"] != true {
		t.Fatalf("service = %#v", svc)
	}
	unowned := decode(t, do(h, "/api/panes?unowned=1", asUser()))["panes"].([]any)
	if len(unowned) != 1 || unowned[0].(map[string]any)["pane_id"] != "w2:p1" || unowned[0].(map[string]any)["scratch"] != true {
		t.Fatalf("unowned = %#v", unowned)
	}
	if rec := do(h, "/api/panes", asBot()); rec.Code != http.StatusForbidden {
		t.Fatalf("bot status = %d", rec.Code)
	}
}

func TestScheduleGetByIdAndCodeWithRecentAndDeletedIs404(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	for _, path := range []string{"/api/schedules/sch1", "/api/schedules/S7"} {
		rec := do(h, path, asUser())
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d body = %s", path, rec.Code, rec.Body.String())
		}
		m := decode(t, rec)
		if m["id"] != "sch1" || m["code"] != "S7" || m["bot_available"] != true || m["bot_dedicated"] != false {
			t.Fatalf("%s: schedule = %#v", path, m)
		}
		if open := m["open"].(map[string]any); open["id"] != "occ-2" {
			t.Fatalf("open = %#v", open)
		}
		if last := m["last"].(map[string]any); last["id"] != "occ-1" || last["duration_ms"] != nil {
			t.Fatalf("last = %#v", last)
		}
		if recent := m["recent"].([]any); len(recent) != 2 || recent[0].(map[string]any)["id"] != "occ-2" {
			t.Fatalf("recent = %#v", recent)
		}
	}
	rec := do(h, "/api/schedules/sch-gone", asUser())
	if rec.Code != http.StatusNotFound || rec.Body.String() != `{"error":"not_found","what":"schedule"}` {
		t.Fatalf("deleted: status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestScheduleHistoryPagesAndValidates(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	m := decode(t, do(h, "/api/schedules/sch1/history", asUser()))
	if m["limit"] != float64(20) || m["offset"] != float64(0) || len(m["occurrences"].([]any)) != 2 {
		t.Fatalf("default page = %#v", m)
	}
	m = decode(t, do(h, "/api/schedules/sch1/history?limit=1&offset=1", asUser()))
	occs := m["occurrences"].([]any)
	if len(occs) != 1 || occs[0].(map[string]any)["id"] != "occ-1" {
		t.Fatalf("paged = %#v", occs)
	}
	for _, q := range []string{"?limit=0", "?limit=101", "?offset=-1"} {
		if rec := do(h, "/api/schedules/sch1/history"+q, asUser()); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d", q, rec.Code)
		}
	}
	if rec := do(h, "/api/schedules/nope/history", asUser()); rec.Code != http.StatusNotFound {
		t.Fatalf("missing: status = %d", rec.Code)
	}
}

func TestUnboundIsUnavailable(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	deps.Reset()
	if rec := do(h, "/api/drafts", asUser()); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
}

func routesHandler() http.Handler {
	return routes.Handler(http.NotFoundHandler())
}

func TestScheduleReadPathUTF8BeforeQuery(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	for _, path := range []string{"/api/schedules/%FF", "/api/schedules/%FF/history", "/api/schedules/%FF/history?limit=oops"} {
		t.Run(path, func(t *testing.T) {
			rec := do(h, path, asUser())
			if rec.Code != http.StatusBadRequest || decode(t, rec)["message"] != "Invalid URL: Invalid UTF-8 in `id`" {
				t.Fatalf("user: %d %s", rec.Code, rec.Body.String())
			}
			if rec := do(h, path, nil); rec.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestScheduleStoredNumbersMatchRustJSON(t *testing.T) {
	h := chain(t, openSeeded(t, `
UPDATE schedules SET spec_json='{"time":"12:00","score":0.00048699999999999997,"count":9007199254740993}' WHERE id='sch1';
UPDATE schedule_occurrences SET runner_json='{"score":0.00048699999999999997,"count":9007199254740993}' WHERE id='occ-1';
`))
	for _, path := range []string{"/api/schedules/sch1", "/api/schedules/sch1/history"} {
		rec := do(h, path, asUser())
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"count":9007199254740993,"score":0.000487`) {
			t.Fatalf("%s did not retain Rust stored numbers: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}
