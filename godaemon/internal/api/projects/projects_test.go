package projects

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"

	_ "modernc.org/sqlite"
)

const uiToken = "ui-test-token"
const botToken = "bot-test-token"

const seed = `
INSERT INTO projects (id, path, label, host, created_at, mode) VALUES ('p1', '/work/p1', 'P1', 'local', '2026-01-01T00:00:00Z', 'parent_child');
INSERT INTO projects (id, path, label, host, created_at, deleted_at) VALUES ('gone', '/work/gone', 'Gone', 'local', '2026-01-01T00:00:00Z', '2026-02-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('b1', 'p1', 'bot1', 'claude', '` + botToken + `', '2026-01-01T00:00:00Z', NULL);
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('b2', 'p1', 'sched', 'claude', 'tok2', '2026-01-01T00:00:00Z', 'scheduler');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at, deleted_at) VALUES ('b3', 'p1', 'old', 'codex', 'm1', 'tok3', '2026-01-01T00:00:00Z', '2026-03-01T00:00:00Z');
INSERT INTO panes (pane_id, host, kind, project_id, cwd, listen_ports, last_output_at, first_seen, last_seen, owned_by)
  VALUES ('w1:p1', 'local', 'service', 'p1', '/a', '8080', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'bot');
INSERT INTO panes (pane_id, host, kind, project_id, cwd, last_output_at, first_seen, last_seen, owned_by)
  VALUES ('w1:p2', 'local', 'shell', 'p1', '/b', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'bot');
INSERT INTO pane_aliases (key, alias, updated_at) VALUES ('["local","/a",["port",8080]]', 'api', '2026-01-01T00:00:00Z');
INSERT INTO lineage_sessions (id, project_id, line, session_id, input_tokens, cached_input_tokens, output_tokens, state, created_at, updated_at)
  VALUES ('ls1', 'p1', 'web', 'sess-1', 200, 50, 10, 'checkpoint', '2026-01-02T00:00:00Z', '2026-01-02T00:00:00Z');
INSERT INTO lineage_sessions (id, project_id, line, session_id, input_tokens, state, created_at, updated_at)
  VALUES ('ls0', 'p1', 'web', 'sess-0', 0, 'retired', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO lineage_claims (id, project_id, line, mode, base_session_id, state, created_at, updated_at)
  VALUES ('lc1', 'p1', 'web', 'fork', 'sess-1', 'open', '2026-01-03T00:00:00Z', '2026-01-03T00:00:00Z');
INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, enabled, generation, notify, code_no, created_at, updated_at)
  VALUES ('sch1', 'p1', 'b1', 'nightly', 'run it', 'daily', 'UTC', '{"mode":"daily","time":"09:00"}', 1, 1, 'failure', 7, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, status, attempt_no, created_at, updated_at)
  VALUES ('occ-open', 'sch1', 'scheduled', '2026-01-05T09:00:00Z', 1, 'b1', 'run it', 'pending', 1, '2026-01-05T09:00:00Z', '2026-01-05T09:00:00Z');
INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, status, attempt_no, outcome, created_at, updated_at, first_started_at, attempt_started_at)
  VALUES ('occ-done', 'sch1', 'scheduled', '2026-01-04T09:00:00Z', 1, 'b1', 'run it', 'done', 1, 'success', '2026-01-04T09:00:00Z', '2026-01-04T09:00:10Z', '2026-01-04T09:00:00Z', '2026-01-04T09:00:00Z');
INSERT INTO schedule_attempts (occurrence_id, attempt_no, outcome, outcome_summary, finished_at, started_at, runner_json)
  VALUES ('occ-done', 1, 'success', 'ok', '2026-01-04T09:00:10Z', '2026-01-04T09:00:00Z', '{"kind":"claude"}');
`

type fixture struct {
	mux      http.Handler
	upstream *[]string
}

func setup(t *testing.T) fixture {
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
	for _, stmt := range []string{string(fresh), seed} {
		if _, err := rw.Exec(stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if _, err := rw.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaguard.PinnedVersion)); err != nil {
		t.Fatal(err)
	}
	if err := rw.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })

	var hits []string
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		_, _ = w.Write([]byte("upstream"))
	})
	deps.Configure(deps.Deps{DB: ro, UIToken: auth.Fixed(uiToken), Upstream: upstream})
	t.Cleanup(func() { deps.Reset() })
	return fixture{mux: routes.Handler(http.NotFoundHandler()), upstream: &hits}
}

func (f fixture) get(t *testing.T, path string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Body.Len() > 0 && strings.HasPrefix(strings.TrimSpace(rec.Body.String()), "{") {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("GET %s: body is not JSON: %v\n%s", path, err, rec.Body.String())
		}
	}
	return rec.Code, body
}

func asUser() map[string]string {
	return map[string]string{"X-AM-Token": uiToken}
}

func asBot() map[string]string {
	return map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": botToken}
}

func list(t *testing.T, body map[string]any, key string) []any {
	t.Helper()
	v, ok := body[key].([]any)
	if !ok {
		t.Fatalf("%s is not an array: %#v", key, body[key])
	}
	return v
}

func TestDeletedBotsListsOnlyDeletedTopLevelUserBots(t *testing.T) {
	f := setup(t)
	code, body := f.get(t, "/api/projects/p1/deleted-bots", asUser())
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	bots := list(t, body, "bots")
	if len(bots) != 1 {
		t.Fatalf("bots = %#v", bots)
	}
	b := bots[0].(map[string]any)
	if b["id"] != "b3" || b["model"] != "m1" || b["kind"] != "codex" || b["deleted_at"] != "2026-03-01T00:00:00Z" {
		t.Fatalf("bot = %#v", b)
	}
}

func TestDeletedBotsEmptyIsArrayAndMissingProjectIs404(t *testing.T) {
	f := setup(t)
	code, body := f.get(t, "/api/projects/gone/deleted-bots", asUser())
	if code != http.StatusOK || len(list(t, body, "bots")) != 0 {
		t.Fatalf("soft-deleted project still lists: %d %#v", code, body)
	}
	code, body = f.get(t, "/api/projects/nope/deleted-bots", asUser())
	if code != http.StatusNotFound || body["what"] != "project" {
		t.Fatalf("missing project: %d %#v", code, body)
	}
}

func TestPanesAreUserOnlyAndCarryAliasAndReadOnly(t *testing.T) {
	f := setup(t)
	code, body := f.get(t, "/api/projects/p1/panes", asUser())
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if body["host"] != "local" || body["project_id"] != "p1" {
		t.Fatalf("body = %#v", body)
	}
	panes := list(t, body, "panes")
	if len(panes) != 2 {
		t.Fatalf("panes = %d", len(panes))
	}
	svc := panes[0].(map[string]any)
	if svc["pane_id"] != "w1:p1" || svc["alias"] != "api" || svc["read_only"] != true {
		t.Fatalf("service pane = %#v", svc)
	}
	if !reflect.DeepEqual(svc["listen_ports"], []any{float64(8080)}) {
		t.Fatalf("listen_ports = %#v", svc["listen_ports"])
	}
	shell := panes[1].(map[string]any)
	if shell["alias"] != nil || shell["read_only"] != false || !reflect.DeepEqual(shell["listen_ports"], []any{}) {
		t.Fatalf("shell pane = %#v", shell)
	}

	code, body = f.get(t, "/api/projects/p1/panes", asBot())
	if code != http.StatusForbidden || body["reason"] != "user_only" {
		t.Fatalf("bot on panes: %d %#v", code, body)
	}
	if len(*f.upstream) != 0 {
		t.Fatalf("user-only route must not proxy: %v", *f.upstream)
	}
}

func TestLineageListFiltersAndOrders(t *testing.T) {
	f := setup(t)
	code, body := f.get(t, "/api/projects/p1/lineage", asUser())
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	sessions := list(t, body, "sessions")
	if len(sessions) != 2 || sessions[0].(map[string]any)["id"] != "ls1" {
		t.Fatalf("checkpoint must sort first: %#v", sessions)
	}
	if sessions[0].(map[string]any)["context_tokens"] != nil || sessions[0].(map[string]any)["tokens_include_parent"] != false {
		t.Fatalf("session = %#v", sessions[0])
	}

	_, body = f.get(t, "/api/projects/p1/lineage?state=retired", asUser())
	if got := list(t, body, "sessions"); len(got) != 1 || got[0].(map[string]any)["id"] != "ls0" {
		t.Fatalf("state filter: %#v", got)
	}

	code, body = f.get(t, "/api/projects/p1/lineage?line=bad%20line", asUser())
	if code != http.StatusBadRequest || body["field"] != "line" {
		t.Fatalf("bad line: %d %#v", code, body)
	}
	code, body = f.get(t, "/api/projects/p1/lineage?state=bogus", asUser())
	if code != http.StatusBadRequest || body["reason"] != "invalid_lineage_field" || body["field"] != "state" {
		t.Fatalf("bad state: %d %#v", code, body)
	}
	code, body = f.get(t, "/api/projects/gone/lineage", asUser())
	if code != http.StatusNotFound || body["what"] != "project" {
		t.Fatalf("deleted project: %d %#v", code, body)
	}
}

func TestLineageStatsSummarizesEachLine(t *testing.T) {
	f := setup(t)
	code, body := f.get(t, "/api/projects/p1/lineage/stats", asUser())
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	lines := list(t, body, "lines")
	if len(lines) != 1 {
		t.Fatalf("lines = %#v", lines)
	}
	st := lines[0].(map[string]any)
	if st["line"] != "web" || st["open_claims_count"] != float64(1) {
		t.Fatalf("stat = %#v", st)
	}
	if cp := st["checkpoint"].(map[string]any); cp["session_id"] != "sess-1" {
		t.Fatalf("checkpoint = %#v", cp)
	}
	if claims := list(t, st, "recent_claims"); len(claims) != 1 || claims[0].(map[string]any)["mode"] != "fork" {
		t.Fatalf("claims = %#v", claims)
	}
	tok := st["tokens"].(map[string]any)
	if tok["input_tokens"] != float64(200) || tok["saved_input_tokens"] != float64(50) || tok["hit_ratio"] != 0.25 {
		t.Fatalf("tokens = %#v", tok)
	}
}

func TestLineageStatsEmptyProjectIsEmptyArray(t *testing.T) {
	f := setup(t)
	code, body := f.get(t, "/api/projects/p1/lineage/stats", asUser())
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if _, ok := body["lines"].([]any); !ok {
		t.Fatalf("lines should not be null: %#v", body)
	}
}

func TestBotOnScopedRoutesIsProxiedToRust(t *testing.T) {
	f := setup(t)
	for _, path := range []string{"/api/projects/p1/lineage", "/api/projects/p1/lineage/stats"} {
		code, _ := f.get(t, path, asBot())
		if code != http.StatusOK {
			t.Fatalf("%s: status = %d", path, code)
		}
	}
	want := []string{"/api/projects/p1/lineage", "/api/projects/p1/lineage/stats"}
	if !reflect.DeepEqual(*f.upstream, want) {
		t.Fatalf("proxied = %v, want %v", *f.upstream, want)
	}
}

func TestUnauthenticatedReadsAreRejectedWithoutReachingRust(t *testing.T) {
	f := setup(t)
	if code, _ := f.get(t, "/api/projects/p1/deleted-bots", nil); code != http.StatusUnauthorized {
		t.Fatalf("deleted-bots anonymous: status = %d", code)
	}
	if len(*f.upstream) != 0 {
		t.Fatalf("user-only route reached Rust: %#v", *f.upstream)
	}
	for _, path := range []string{"/api/projects/p1/lineage", "/api/projects/p1/schedules"} {
		if code, _ := f.get(t, path, nil); code != http.StatusUnauthorized {
			t.Fatalf("%s anonymous: status = %d", path, code)
		}
	}
	if len(*f.upstream) != 0 {
		t.Fatalf("anonymous reads reached Rust: %#v", *f.upstream)
	}
}

func TestSchedulesUserViewCarriesOpenLastAndFlags(t *testing.T) {
	f := setup(t)
	code, body := f.get(t, "/api/projects/p1/schedules", asUser())
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	schedules := list(t, body, "schedules")
	if len(schedules) != 1 {
		t.Fatalf("schedules = %#v", schedules)
	}
	s := schedules[0].(map[string]any)
	if s["code"] != "S7" || s["bot_available"] != true || s["bot_dedicated"] != false || s["enabled"] != true {
		t.Fatalf("schedule = %#v", s)
	}
	if !reflect.DeepEqual(s["spec"], map[string]any{"mode": "daily", "time": "09:00"}) {
		t.Fatalf("spec = %#v", s["spec"])
	}
	open := s["open"].(map[string]any)
	if open["id"] != "occ-open" || open["status"] != "pending" || open["duration_ms"] != nil {
		t.Fatalf("open = %#v", open)
	}
	last := s["last"].(map[string]any)
	if last["id"] != "occ-done" || last["outcome"] != "success" || last["duration_ms"] != float64(10000) {
		t.Fatalf("last = %#v", last)
	}
	if last["runner"] != nil {
		t.Fatalf("occurrence runner_json is NULL, runner must be null: %#v", last["runner"])
	}
	attempts := list(t, last, "attempts")
	if len(attempts) != 1 || attempts[0].(map[string]any)["duration_ms"] != float64(10000) {
		t.Fatalf("attempts = %#v", attempts)
	}
	if runner := attempts[0].(map[string]any)["runner"].(map[string]any); runner["kind"] != "claude" {
		t.Fatalf("attempt runner = %#v", runner)
	}
	if last["turn_status"] != nil || last["running_since"] != nil {
		t.Fatalf("no turn bound: %#v", last)
	}
}

func TestNotConfiguredIsUnavailable(t *testing.T) {
	f := setup(t)
	deps.Reset()
	code, body := f.get(t, "/api/projects/p1/panes", asUser())
	if code != http.StatusServiceUnavailable || body["reason"] != "not_configured" {
		t.Fatalf("unconfigured: %d %#v", code, body)
	}
}

func TestProjectReadPathUTF8AfterAuthorization(t *testing.T) {
	f := setup(t)
	for _, suffix := range []string{"schedules", "panes", "deleted-bots", "lineage", "lineage/stats", "lineage?line=a&line=b"} {
		t.Run(suffix, func(t *testing.T) {
			path := "/api/projects/%FF/" + suffix
			code, body := f.get(t, path, asUser())
			if code != http.StatusBadRequest || body["message"] != "Invalid URL: Invalid UTF-8 in `id`" {
				t.Fatalf("user: %d %v", code, body)
			}
			if code, body := f.get(t, path, nil); code != http.StatusUnauthorized {
				t.Fatalf("anonymous: %d %v", code, body)
			}
		})
	}
	if len(*f.upstream) != 0 {
		t.Fatalf("forwarded: %v", *f.upstream)
	}
}
