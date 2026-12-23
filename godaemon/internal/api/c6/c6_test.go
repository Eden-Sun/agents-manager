package c6

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const (
	uiToken  = "ui-token-for-c6-tests-0123456789abcdef"
	botToken = "bot-token-c6-0123456789abcdef0123456"
)

const seedRows = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'proj one', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('b1', 'p1', 'alpha', 'claude', 'bot-token-c6-0123456789abcdef0123456', '2026-01-01T00:00:00Z'),
  ('b2', 'p1', 'old', 'claude', 'bot-token-old-0123456789abcdef0123456', '2026-01-01T00:00:00Z');
UPDATE bots SET deleted_at = '2026-01-02T00:00:00Z' WHERE id = 'b2';
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1', 'b1', '2026-01-01T00:00:00Z'), ('c2', 'b2', '2026-01-01T00:00:00Z');
INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES
  ('m1', 'c1', 'user', '遠端登入 100% a_b', 'web', '2026-01-01T00:00:01Z'),
  ('m2', 'c2', 'assistant', '100% remote axb', 'hook', '2026-01-01T00:00:02Z'),
  ('m3', 'c1', 'assistant', 'other text', 'hook', '2026-01-01T00:00:03Z'),
  ('m4', 'c1', 'user', 'long ' || hex(zeroblob(9000)), 'web', '2026-01-01T00:00:04Z');
INSERT INTO supervisor_approvals (id, supervisor_id, requester, purpose, scope, status, created_at, updated_at, requester_unverified) VALUES
  ('a1', 'AGM', 'b1', 'restart', 'bots/b1', 'approved', '2026-01-01T00:00:10Z', '2026-01-01T00:00:11Z', 0),
  ('a2', 'AGM', 'b1', 'rebuild', 'daemon', 'pending', '2026-01-02T00:00:10Z', '2026-01-02T00:00:10Z', 1);
INSERT INTO supervisor_notes (id, supervisor_id, kind, body, created_at) VALUES
  ('n1', 'AGM', 'approval_decision', '{"approval_id":"a1","decision":"approve"}', '2026-01-01T00:00:12Z'),
  ('n2', 'AGM', 'approval_decision', 'not json', '2026-01-01T00:00:13Z'),
  ('n3', 'AGM', 'approval_decision', '{"approval_id":"zz"}', '2026-01-01T00:00:14Z');
INSERT INTO supervisor_leases (resource, owner, fence, expires_at, released_at, detail_json) VALUES
  ('daemon-swap', 'b1', 3, '2999-01-01T00:00:00Z', NULL, '{}'),
  ('build-slot', 'b1', 1, '2000-01-01T00:00:00Z', NULL, '{}');
INSERT INTO supervisor_incidents (id, supervisor_id, kind, resource, severity, status, detail_json, occurrences, first_seen_at, last_seen_at, resolved_at) VALUES
  ('i1', 'AGM', 'bot_stopped', 'b1', 'degraded', 'open', '{"why":"x"}', 2, '2026-01-01T00:00:00Z', '2026-01-01T01:00:00Z', NULL),
  ('i2', 'AGM', 'host_disconnected', 'm4p', 'degraded', 'resolved', 'not json', 1, '2026-01-02T00:00:00Z', '2026-01-02T00:00:00Z', '2026-01-02T01:00:00Z');
INSERT INTO supervisor_assignments (id, supervisor_id, target_bot_id, client_request_id, text, status, created_at, updated_at, expects_review, attempts, busy_rounds, ownership_json) VALUES
  ('s1', 'AGM', 'b1', 'crid-1', 'first', 'awaiting_review', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 1, 1, 0, '["src/a.rs"]'),
  ('s2', 'AGM', 'b1', 'crid-2', 'second', 'completed', '2026-01-02T00:00:00Z', '2026-01-02T00:00:00Z', 1, 1, 0, NULL),
  ('s3', 'AGM', 'b1', 'crid-3', 'third', 'queued', '2026-01-03T00:00:00Z', '2026-01-03T00:00:00Z', 0, 0, 2, NULL);
INSERT INTO supervisor_reviews (id, supervisor_id, assignment_id, decision, from_status, to_status, actor, created_at) VALUES
  ('r1', 'AGM', 's1', 'accept', 'awaiting_review', 'completed', 'AGM:patrol', '2026-01-01T00:01:00Z');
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
	seed := fmt.Sprintf("PRAGMA user_version = %d;\n", schemaguard.PinnedVersion) + seedRows + rows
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

var (
	asUser = map[string]string{"X-AM-Token": uiToken}
	asBot  = map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": botToken}
)

func decode(t *testing.T, body string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("not JSON: %s", body)
	}
	return v
}

func wantJSON(t *testing.T, body, want string) {
	t.Helper()
	if got, w := decode(t, body), decode(t, want); !reflect.DeepEqual(got, w) {
		t.Fatalf("body = %s\nwant  %s", body, want)
	}
}

func TestApprovalsListsNewestFirstWithItsDecisionHistory(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/approvals", asUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	wantJSON(t, rec.Body.String(), `{"approvals":[
	  {"id":"a2","requester":"b1","purpose":"rebuild","scope":"daemon","target_commit":null,"status":"pending","decided_by":null,"decided_at":null,"reason":null,"request_reason":null,"expires_at":null,"client_request_id":null,"requester_unverified":true,"wait_since":null,"created_at":"2026-01-02T00:00:10Z","updated_at":"2026-01-02T00:00:10Z","decisions":[]},
	  {"id":"a1","requester":"b1","purpose":"restart","scope":"bots/b1","target_commit":null,"status":"approved","decided_by":null,"decided_at":null,"reason":null,"request_reason":null,"expires_at":null,"client_request_id":null,"requester_unverified":false,"wait_since":null,"created_at":"2026-01-01T00:00:10Z","updated_at":"2026-01-01T00:00:11Z","decisions":[{"approval_id":"a1","decision":"approve","at":"2026-01-01T00:00:12Z"}]}
	]}`)
}

func TestApprovalByIdReturnsOnlyThatOneAndUnknownIsEmpty(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/approvals?id=a1", asUser)
	if !strings.Contains(rec.Body.String(), `"id":"a1"`) || strings.Contains(rec.Body.String(), `"id":"a2"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if rec := do(h, "/api/supervisor/approvals?id=nope", asUser); rec.Body.String() != `{"approvals":[]}` {
		t.Fatalf("unknown body = %s", rec.Body.String())
	}
}

func TestLeasesReportHeldFromTheExpiryTimestamp(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/leases", asUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	wantJSON(t, rec.Body.String(), `{"leases":[
	  {"resource":"build-slot","owner":"b1","approval_id":null,"fence":1,"target_commit":null,"acquired_at":null,"expires_at":"2000-01-01T00:00:00Z","released_at":null,"held":false},
	  {"resource":"daemon-swap","owner":"b1","approval_id":null,"fence":3,"target_commit":null,"acquired_at":null,"expires_at":"2999-01-01T00:00:00Z","released_at":null,"held":true}
	]}`)
}

func TestIncidentsDefaultToOpenAndAllIncludesResolvedNewestFirst(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/incidents", asUser)
	wantJSON(t, rec.Body.String(), `{"incidents":[{"id":"i1","kind":"bot_stopped","resource":"b1","severity":"degraded","status":"open","detail":{"why":"x"},"occurrences":2,"first_seen_at":"2026-01-01T00:00:00Z","last_seen_at":"2026-01-01T01:00:00Z","resolved_at":null}],"open":1,"all":false}`)
	rec = do(h, "/api/supervisor/incidents?all=1", asUser)
	wantJSON(t, rec.Body.String(), `{"incidents":[{"id":"i2","kind":"host_disconnected","resource":"m4p","severity":"degraded","status":"resolved","detail":{},"occurrences":1,"first_seen_at":"2026-01-02T00:00:00Z","last_seen_at":"2026-01-02T00:00:00Z","resolved_at":"2026-01-02T01:00:00Z"},{"id":"i1","kind":"bot_stopped","resource":"b1","severity":"degraded","status":"open","detail":{"why":"x"},"occurrences":2,"first_seen_at":"2026-01-01T00:00:00Z","last_seen_at":"2026-01-01T01:00:00Z","resolved_at":null}],"open":1,"all":true}`)
}

func TestEvidenceNeedsAQueryAndEscapesLikeWildcards(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	if rec := do(h, "/api/supervisor/evidence", asUser); rec.Code != http.StatusBadRequest || rec.Body.String() != "{\"error\":\"bad_request\",\"message\":\"Failed to deserialize query string: missing field `q`\"}" {
		t.Fatalf("missing q: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(h, "/api/supervisor/evidence?q=", asUser); rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"bad_request","message":"q must contain 1–500 characters"}` {
		t.Fatalf("empty q = %d %s", rec.Code, rec.Body.String())
	}
	rec := do(h, "/api/supervisor/evidence?q=100%25", asUser)
	if !strings.Contains(rec.Body.String(), `"id":"m1"`) || !strings.Contains(rec.Body.String(), `"id":"m2"`) {
		t.Fatalf("100%% body = %s", rec.Body.String())
	}
	rec = do(h, "/api/supervisor/evidence?q=a_b", asUser)
	if !strings.Contains(rec.Body.String(), `"id":"m1"`) || strings.Contains(rec.Body.String(), `"id":"m2"`) {
		t.Fatalf("a_b body = %s", rec.Body.String())
	}
}

func TestEvidenceIncludesDeletedBotsAndTruncatesLongContent(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/evidence?q=remote", asUser)
	v := decode(t, rec.Body.String()).(map[string]any)
	msgs := v["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["bot_deleted"] != true || msgs[0].(map[string]any)["id"] != "m2" {
		t.Fatalf("deleted bot body = %s", rec.Body.String())
	}
	rec = do(h, "/api/supervisor/evidence?q=long", asUser)
	m := decode(t, rec.Body.String()).(map[string]any)["messages"].([]any)[0].(map[string]any)
	if m["truncated"] != true || len([]rune(m["content"].(string))) != 16000 {
		t.Fatalf("long content = truncated %v, runes %d", m["truncated"], len([]rune(m["content"].(string))))
	}
	rec = do(h, "/api/supervisor/evidence?q=remote", asUser)
	if decode(t, rec.Body.String()).(map[string]any)["messages"].([]any)[0].(map[string]any)["truncated"] != false {
		t.Fatalf("short content truncated: %s", rec.Body.String())
	}
}

func TestEvidencePagesWithTheCursorItReturns(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/evidence?q=%25&limit=1", asUser)
	first := decode(t, rec.Body.String()).(map[string]any)
	if first["has_more"] != true || len(first["messages"].([]any)) != 1 {
		t.Fatalf("page1 = %s", rec.Body.String())
	}
	cursor, _ := first["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("no cursor: %s", rec.Body.String())
	}
	rec = do(h, "/api/supervisor/evidence?q=%25&limit=1&before="+strings.NewReplacer("[", "%5B", "]", "%5D", `"`, "%22", ",", "%2C").Replace(cursor), asUser)
	second := decode(t, rec.Body.String()).(map[string]any)
	if len(second["messages"].([]any)) != 1 || second["messages"].([]any)[0].(map[string]any)["id"] == first["messages"].([]any)[0].(map[string]any)["id"] {
		t.Fatalf("page2 = %s", rec.Body.String())
	}
	if rec := do(h, "/api/supervisor/evidence?q=x&before=nope", asUser); rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"bad_request","message":"invalid evidence cursor"}` {
		t.Fatalf("bad cursor = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAssignmentListFiltersByOpenOrOneStatusAndRejectsUnknown(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/assignments?status=open", asUser)
	v := decode(t, rec.Body.String()).(map[string]any)
	ids := []string{}
	for _, a := range v["assignments"].([]any) {
		ids = append(ids, a.(map[string]any)["id"].(string))
	}
	if !reflect.DeepEqual(ids, []string{"s3", "s1"}) || v["status"] != "open" || v["has_more"] != false {
		t.Fatalf("open body = %s", rec.Body.String())
	}
	rec = do(h, "/api/supervisor/assignments?status=completed", asUser)
	if !strings.Contains(rec.Body.String(), `"id":"s2"`) || strings.Contains(rec.Body.String(), `"id":"s1"`) {
		t.Fatalf("completed body = %s", rec.Body.String())
	}
	rec = do(h, "/api/supervisor/assignments?status=bogus", asUser)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "status must be `open` or one of") {
		t.Fatalf("bogus = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAssignmentListPagesAndKeepsItsOwnRows(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/assignments?limit=2", asUser)
	v := decode(t, rec.Body.String()).(map[string]any)
	if v["has_more"] != true || v["limit"] != float64(2) || v["status"] != nil || len(v["assignments"].([]any)) != 2 {
		t.Fatalf("page = %s", rec.Body.String())
	}
	cur, _ := v["next_cursor"].(string)
	if cur == "" {
		t.Fatal("no cursor")
	}
	if rec := do(h, "/api/supervisor/assignments?before=%5Bbad", asUser); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid assignment cursor") {
		t.Fatalf("bad cursor = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAssignmentDetailCarriesItsReviewsAndUnknownIsNotFound(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/assignments/s1", asUser)
	v := decode(t, rec.Body.String()).(map[string]any)
	if v["id"] != "s1" || v["awaiting_review"] != true || v["open"] != true || v["kind"] != "task" {
		t.Fatalf("detail = %s", rec.Body.String())
	}
	if !reflect.DeepEqual(v["ownership"], []any{"src/a.rs"}) {
		t.Fatalf("ownership = %v", v["ownership"])
	}
	reviews := v["reviews"].([]any)
	if len(reviews) != 1 || reviews[0].(map[string]any)["decision"] != "accept" {
		t.Fatalf("reviews = %s", rec.Body.String())
	}
	if rec := do(h, "/api/supervisor/assignments/nope", asUser); rec.Code != http.StatusNotFound || rec.Body.String() != `{"error":"not_found","what":"assignment"}` {
		t.Fatalf("missing = %d %s", rec.Code, rec.Body.String())
	}
}

func TestEveryC6RouteRefusesPlainBotsAndAnonymousItself(t *testing.T) {
	_ = chain(t, openSeeded(t, ""))
	unhandled := depstest.Live(t, deps.Deps{DB: deps.DB(), UIToken: auth.Fixed(uiToken)})
	h := routes.Handler(http.NotFoundHandler())
	for _, path := range []string{"/api/supervisor/approvals", "/api/supervisor/leases", "/api/supervisor/incidents", "/api/supervisor/evidence?q=x", "/api/supervisor/assignments", "/api/supervisor/assignments/s1"} {
		if rec := do(h, path, asBot); rec.Code != http.StatusForbidden {
			t.Errorf("%s plain bot = %d, want 403 from Go", path, rec.Code)
		}
		if rec := do(h, path, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous = %d, want 401 from Go", path, rec.Code)
		}
		if rec := do(h, path, asUser); rec.Code != http.StatusOK {
			t.Errorf("%s user = %d, want served by Go", path, rec.Code)
		}
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Errorf("requests that reached no Go handler: %v", seen)
	}
}

func TestUnboundDatabaseFailsClosed(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	deps.Reset()
	if rec := do(h, "/api/supervisor/leases", asUser); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestPersonaBuildInputsAndWritingSurfacesStayOnTheProxy(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	for _, path := range []string{"/api/supervisor/persona", "/api/supervisor/responder/persona", "/api/supervisor/build-inputs", "/api/supervisor/handoff", "/api/supervisor/inbox", "/api/supervisor/maintenance/safety"} {
		if rec := do(h, path, asUser); rec.Code != http.StatusNotFound {
			t.Errorf("%s should fall through, got %d", path, rec.Code)
		}
	}
}

func TestAssignmentDetailPathUTF8AfterAuthorization(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	rec := do(h, "/api/supervisor/assignments/%FF", asUser)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("user: %d %s", rec.Code, rec.Body.String())
	}
	wantJSON(t, rec.Body.String(), "{\"error\":\"bad_request\",\"message\":\"Invalid URL: Invalid UTF-8 in `id`\"}")
}

func TestSupervisorReadCursorsRequireExactlyTwoStrings(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	for _, endpoint := range []struct{ name, prefix, message string }{
		{"evidence", "/api/supervisor/evidence?q=test&before=", "invalid evidence cursor"},
		{"assignments", "/api/supervisor/assignments?before=", "invalid assignment cursor"},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			for _, cursor := range []string{`["a",null]`, `[null,null]`, `[null,"a"]`, `["a"]`, `["a","b","c"]`, `["a",1]`, `[1,"a"]`, `null`, `["a","\uD800"]`} {
				t.Run(cursor, func(t *testing.T) {
					rec := do(h, endpoint.prefix+url.QueryEscape(cursor), asUser)
					if rec.Code != http.StatusBadRequest {
						t.Fatalf("cursor: %d %s", rec.Code, rec.Body.String())
					}
					wantJSON(t, rec.Body.String(), `{"error":"bad_request","message":"`+endpoint.message+`"}`)
				})
			}
			rec := do(h, endpoint.prefix+url.QueryEscape(`["",""]`), asUser)
			if rec.Code != http.StatusOK {
				t.Fatalf("two empty strings: %d %s", rec.Code, rec.Body.String())
			}
			for _, tc := range []struct{ name, cursor string }{
				{"paired_surrogate", `["a","\uD83D\uDE00"]`},
				{"plain", `["a","b"]`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rec := do(h, endpoint.prefix+url.QueryEscape(tc.cursor), asUser)
					if rec.Code != http.StatusOK {
						t.Fatalf("cursor: %d %s", rec.Code, rec.Body.String())
					}
				})
			}
		})
	}
}

func TestSupervisorStoredNumbersMatchRustJSON(t *testing.T) {
	h := chain(t, openSeeded(t, `
UPDATE supervisor_notes SET body='{"approval_id":"a1","score":0.00048699999999999997,"count":9007199254740993}' WHERE kind='approval_decision';
UPDATE supervisor_incidents SET detail_json='{"score":0.00048699999999999997,"count":9007199254740993}' WHERE id='i1';
UPDATE supervisor_incidents SET detail_json='{"score":1e400,"invalid_fixture":true}' WHERE id='i2';
INSERT INTO supervisor_notes (id, supervisor_id, kind, body, created_at)
VALUES ('bad-number', 'AGM', 'approval_decision', '{"approval_id":"a1","score":1e400,"invalid_fixture":true}', '2026-01-01T00:00:13Z');
`))
	for _, path := range []string{"/api/supervisor/approvals?id=a1", "/api/supervisor/incidents?all=1"} {
		rec := do(h, path, asUser)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"count":9007199254740993,"score":0.000487`) ||
			strings.Contains(rec.Body.String(), "invalid_fixture") {
			t.Fatalf("%s did not retain Rust stored numbers: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}
