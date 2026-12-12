package schedules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules/schedulestest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const runSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/p1', 'p1', '2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, role) VALUES ('b1', 'p1', 'b1', 'claude', 'tok', '2026-01-01T00:00:00.000Z', 'scheduler');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1', 'b1', '2026-01-01T00:00:00.000Z');
INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, enabled, generation, created_at, updated_at, code_no) VALUES
  ('s1', 'p1', 'b1', 'n', 'do it', 'daily', 'UTC', '{"mode":"daily","time":"09:00"}', 1, 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z', 7),
  ('s-off', 'p1', 'b1', 'off', 'do it', 'daily', 'UTC', '{"mode":"daily","time":"09:00"}', 0, 1, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z', 8);`

func runEnv(t *testing.T) (*db.CoreStore, *upstreamSpy) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, runSeed)
	d, _ := schedulestest.Deps(context.Background())
	host, err := schedules.NewLiveHost(d)
	if err != nil {
		t.Fatal(err)
	}
	Configure(store, schedules.NewRunner(store, host), host)
	t.Cleanup(Reset)
	t.Setenv(deps.P2GroupsEnv, group)
	dir, ro := testdb.Fresh(t, runSeed)
	up := &upstreamSpy{}
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(handlerToken), Upstream: up})
	t.Cleanup(deps.Reset)
	return store, up
}

func count(t *testing.T, store *db.CoreStore, query string) int {
	t.Helper()
	n := -1
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := rows.Scan(&n); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func run(t *testing.T, id, raw string) (int, map[string]any) {
	t.Helper()
	w := send(http.MethodPost, "/api/schedules/"+id+"/run", raw, "X-AM-Token", handlerToken)
	return w.Code, body(t, w.Body.Bytes())
}

func occurrence(t *testing.T, code int, v map[string]any) map[string]any {
	t.Helper()
	o, _ := v["occurrence"].(map[string]any)
	if code != http.StatusOK || len(v) != 1 || o == nil {
		t.Fatalf("%d %v", code, v)
	}
	return o
}

func TestARunNeedsAJSONBodyButEveryFieldHasADefault(t *testing.T) {
	store, up := runEnv(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/schedules/s1/run", strings.NewReader(`{}`))
	r.Header.Set("X-AM-Token", handlerToken)
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("no content type: %d %s", w.Code, w.Body)
	}
	for raw, want := range map[string]int{
		"": http.StatusBadRequest, "{": http.StatusBadRequest, "{} x": http.StatusBadRequest,
		`{"dry_run":"yes"}`: http.StatusUnprocessableEntity, `{"dry_run":null}`: http.StatusUnprocessableEntity, `{"client_request_id":5}`: http.StatusUnprocessableEntity, `"x"`: http.StatusUnprocessableEntity,
	} {
		if code, v := run(t, "s1", raw); code != want || v["error"] != "bad_request" {
			t.Errorf("%q: %d %v, want %d", raw, code, v, want)
		}
	}
	if n := count(t, store, "SELECT COUNT(*) FROM schedule_occurrences"); n != 0 || up.hits != 0 {
		t.Fatalf("a refused body ran %d times, upstream %d", n, up.hits)
	}
	code, v := run(t, "S7", `{"client_request_id":null,"unknown":1}`)
	if o := occurrence(t, code, v); o["source"] != "manual" || o["schedule_id"] != "s1" {
		t.Fatalf("%v", o)
	}
	if n := count(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE client_request_id IS NULL AND prompt = 'do it' AND source = 'manual'"); n != 1 {
		t.Fatalf("defaults: %d", n)
	}
	if n := count(t, store, "SELECT (SELECT COUNT(*) FROM schedule_manual_requests) + (SELECT COUNT(*) FROM schedule_dry_run_requests)"); n != 0 {
		t.Fatalf("a run without an id binds none: %d", n)
	}
}

func TestTheRequestIDIsJudgedBeforeAnythingElse(t *testing.T) {
	store, _ := runEnv(t)
	for _, id := range []string{"s1", "s-off", "nope"} {
		for _, crid := range []string{"", "has space", "中文", strings.Repeat("a", 129), "a/b", "a\\n"} {
			code, v := run(t, id, `{"client_request_id":"`+crid+`"}`)
			if code != http.StatusBadRequest || v["error"] != "bad_request" || v["message"] != "client_request_id 要是 1 到 128 個字元（英數字與 - _ . :）" {
				t.Errorf("%s %q: %d %v", id, crid, code, v)
			}
		}
	}
	if n := count(t, store, "SELECT (SELECT COUNT(*) FROM schedule_occurrences) + (SELECT COUNT(*) FROM schedule_manual_requests) + (SELECT COUNT(*) FROM schedule_dry_run_requests)"); n != 0 {
		t.Fatalf("wrote %d rows", n)
	}
	if code, v := run(t, "nope", `{"client_request_id":"ok-1"}`); code != http.StatusNotFound || v["what"] != "schedule" {
		t.Fatalf("%d %v", code, v)
	}
	if code, v := run(t, "s-off", `{"client_request_id":"ok-1"}`); code != http.StatusConflict || v["error"] != "schedule_disabled" {
		t.Fatalf("%d %v", code, v)
	}
	if code, v := run(t, "s1", `{"client_request_id":"`+strings.Repeat("a", 125)+`-_."}`); code != http.StatusOK {
		t.Fatalf("128 characters are allowed: %d %v", code, v)
	}
}

func TestTheSameRequestSentAgainDoesNotRunTwice(t *testing.T) {
	store, _ := runEnv(t)
	code, v := run(t, "s1", `{"client_request_id":"run:1"}`)
	first := occurrence(t, code, v)
	for range 2 {
		code, v = run(t, "s1", `{"client_request_id":"run:1"}`)
		if o := occurrence(t, code, v); o["id"] != first["id"] {
			t.Fatalf("%v != %v", o["id"], first["id"])
		}
	}
	once := func(why string) {
		t.Helper()
		if n := count(t, store, "SELECT COUNT(*) FROM schedule_occurrences"); n != 1 {
			t.Fatalf("%s: %d occurrences", why, n)
		}
		if n := count(t, store, "SELECT COUNT(*) FROM turns"); n != 1 {
			t.Fatalf("%s: %d turns", why, n)
		}
	}
	once("while open")
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		if err := schedules.FinishOpen(context.Background(), q, first["id"].(string), "done", "", db.Now()); err != nil {
			return err
		}
		_, err := q.ExecContext(context.Background(), "UPDATE schedules SET enabled = 0 WHERE id = 's1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, v = run(t, "s1", `{"client_request_id":"run:1"}`)
	if o := occurrence(t, code, v); o["id"] != first["id"] || o["status"] != "done" {
		t.Fatalf("a finished run answers its own request, even when the schedule is off: %v", o)
	}
	once("after it finished")
}

func TestADryRunKeepsItsOwnRequestIDsAndSaysWhatItIs(t *testing.T) {
	store, _ := runEnv(t)
	code, v := run(t, "s1", `{"client_request_id":"same","dry_run":true}`)
	dry := occurrence(t, code, v)
	if dry["source"] != "dry_run" {
		t.Fatalf("%v", dry)
	}
	if n := count(t, store, "SELECT COUNT(*) FROM schedule_occurrences WHERE client_request_id IS NULL AND prompt LIKE '試跑：照步驟做到最後一個會產生實際效果的動作之前停下，不要按下、不要送出，回報你看到的畫面與將會執行的動作。%do it'"); n != 1 {
		t.Fatalf("dry prompt: %d", n)
	}
	code, v = run(t, "s1", `{"client_request_id":"same","dry_run":true}`)
	if o := occurrence(t, code, v); o["id"] != dry["id"] {
		t.Fatalf("%v", o)
	}
	if code, v := run(t, "s1", `{"client_request_id":"same"}`); code != http.StatusConflict || v["error"] != "schedule_open" {
		t.Fatalf("a real run must not be answered by the dry one: %d %v", code, v)
	}
}
