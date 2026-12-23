package c1

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const uiTok = "ui-token-for-c1-tests-0123456789abcdef"

type spy = depstest.Unhandled

func seed(responder string) string {
	role := ""
	if responder != "" {
		role = fmt.Sprintf("INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder', '%s', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');", responder)
	}
	return `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'p1', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, parent_bot_id) VALUES
  ('root', 'p1', 'root', 'claude', 'tok-root', '2026-01-01T00:00:00Z', NULL),
  ('child', 'p1', 'child', 'claude', 'tok-child', '2026-01-01T00:00:00Z', 'root'),
  ('other', 'p1', 'other', 'claude', 'tok-other', '2026-01-01T00:00:00Z', NULL);
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c-root', 'root', '2026-01-01T00:00:00Z');
INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES
  ('m1', 'c-root', 'assistant', 'Hello there, this message needs a translation.', 'hook', '2026-01-01T00:00:00Z'),
  ('m2', 'c-root', 'assistant', 'Another message without any cache file.', 'hook', '2026-01-01T00:00:00Z');
INSERT INTO supervisors (id, bot_id, created_at, updated_at) VALUES ('AGM', NULL, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
` + role + `
INSERT INTO release_triage (kind, version, status, entries_json, issue_numbers_json, dispatched_at, assigned_bot_id, dispatch_gen, created_at, updated_at) VALUES
  ('claude', '0.9.0', 'empty', '[]', '[]', NULL, NULL, 0, '2026-01-01', '2026-01-01'),
  ('claude', '0.10.0', 'dispatched', '[{"id":"a1","text":"t","bucket":"kept","categories":["tui"],"rules":["r"]}]', '[]', '2026-01-02', 'root', 1, '2026-01-01', '2026-01-02'),
  ('claude', '0.11.0', 'dispatched', '[]', '[]', '2026-01-03', 'other', 1, '2026-01-01', '2026-01-03');
`
}

func serve(t *testing.T, responder string) (string, *spy, http.Handler) {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed(responder))
	sp := depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(uiTok)})
	return dir, sp, routes.Handler(sp)
}

func get(h http.Handler, path string, hdr map[string]string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h.ServeHTTP(rec, req)
	return rec
}

var (
	user = map[string]string{"X-AM-Token": uiTok}
	root = map[string]string{"X-AM-Bot-Id": "root", "X-AM-Bot-Token": "tok-root"}
	kid  = map[string]string{"X-AM-Bot-Id": "child", "X-AM-Bot-Token": "tok-child"}
	oth  = map[string]string{"X-AM-Bot-Id": "other", "X-AM-Bot-Token": "tok-other"}
)

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return m
}

func versionsOf(t *testing.T, rows []any) []string {
	t.Helper()
	var out []string
	for _, r := range rows {
		out = append(out, r.(map[string]any)["version"].(string))
	}
	return out
}

func TestReleaseTriageUserReadsTheWholeLedgerWithConfig(t *testing.T) {
	dir, sp, h := serve(t, "other")
	cfg := "[release_triage]\npublish = true\nrepo = \"owner/agents\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := get(h, "/api/release-triage", user)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	m := decode(t, rec)
	if !reflect.DeepEqual(versionsOf(t, m["rows"].([]any)), []string{"0.11.0", "0.10.0", "0.9.0"}) {
		t.Fatalf("rows = %s", rec.Body.String())
	}
	if m["publish_enabled"] != true || m["repo"] != "owner/agents" {
		t.Fatalf("config = %v %v", m["publish_enabled"], m["repo"])
	}
	row := m["rows"].([]any)[1].(map[string]any)
	for _, k := range []string{"kind", "version", "status", "entries", "verdicts", "issues", "dispatched_at", "assigned_bot_id", "dispatch_gen", "attempts", "publish_error", "created_at", "updated_at"} {
		if _, ok := row[k]; !ok {
			t.Fatalf("row missing %s: %v", k, row)
		}
	}
	if row["verdicts"] != nil || row["publish_error"] != nil {
		t.Fatalf("NULL columns must be null: %v", row)
	}
	if len(sp.Seen()) != 0 {
		t.Fatalf("user read must not reach Rust, hits = %d", len(sp.Seen()))
	}
}

func TestReleaseTriageVersionParameterIsNormalized(t *testing.T) {
	_, _, h := serve(t, "other")
	rec := get(h, "/api/release-triage?kind=claude&version=0.10.0%20(Claude%20Code)", user)
	if got := versionsOf(t, decode(t, rec)["rows"].([]any)); !reflect.DeepEqual(got, []string{"0.10.0"}) {
		t.Fatalf("rows = %v", got)
	}
}

func TestBotReadsOnlyItsOwnDispatchedRowsAndTheRoleBotReadsAll(t *testing.T) {
	_, _, h := serve(t, "other")
	if got := versionsOf(t, decode(t, get(h, "/api/release-triage?kind=claude", root))["rows"].([]any)); !reflect.DeepEqual(got, []string{"0.10.0"}) {
		t.Fatalf("root (owner of 0.10.0) rows = %v", got)
	}
	if got := versionsOf(t, decode(t, get(h, "/api/release-triage?kind=claude", kid))["rows"].([]any)); !reflect.DeepEqual(got, []string{"0.10.0"}) {
		t.Fatalf("child of root rows = %v", got)
	}
	if got := versionsOf(t, decode(t, get(h, "/api/release-triage?kind=claude", oth))["rows"].([]any)); len(got) != 3 {
		t.Fatalf("responder (role bot) rows = %v", got)
	}
}

func TestBotWithNoOwnedRowsGetsAnEmptyArrayNotNull(t *testing.T) {
	_, _, h := serve(t, "other")
	rec := get(h, "/api/release-triage?kind=claude&version=0.9.0", root)
	if !strings.Contains(rec.Body.String(), `"rows":[]`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestBotIsNotServedWhenTheRoleRowsAreNotThereYet(t *testing.T) {
	_, sp, h := serve(t, "")
	rec := get(h, "/api/release-triage", root)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"error":"not_handled_in_go"`) || len(sp.Seen()) != 1 {
		t.Fatalf("status %d %s unhandled %v", rec.Code, rec.Body.String(), sp.Seen())
	}
}

func TestReleaseTriageNeedsACredential(t *testing.T) {
	_, sp, h := serve(t, "other")
	if rec := get(h, "/api/release-triage", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	if len(sp.Seen()) != 0 {
		t.Fatal("an unauthenticated request must not be proxied")
	}
}

func TestSecureWithoutStateIsNotServed(t *testing.T) {
	sp := depstest.Live(t, deps.Deps{})
	rec := get(routes.Handler(sp), "/api/release-triage", user)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"error":"not_handled_in_go"`) || len(sp.Seen()) != 1 {
		t.Fatalf("status %d %s unhandled %v", rec.Code, rec.Body.String(), sp.Seen())
	}
}

func writeCache(t *testing.T, dir, id, content, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, msgtranslate.CacheDir), 0o700); err != nil {
		t.Fatal(err)
	}
	path := msgtranslate.CachePath(dir, msgtranslate.CacheKey(id, content))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTranslateRecordIsServedFromTheCacheForTheUser(t *testing.T) {
	dir, _, h := serve(t, "other")
	writeCache(t, dir, "m1", "Hello there, this message needs a translation.", `{
	  "translation": "你好，這則訊息需要翻譯。", "model": "claude-haiku-5-5", "prompt_version": "4",
	  "translated_at": "2026-11-21T06:00:00.000Z", "source_head": "Hello",
	  "attempt_log": [{"model": "claude-haiku-5-5", "text": "full text"}]
	}`)
	rec := get(h, "/api/messages/m1/translate-record", user)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	r := body["record"].(map[string]any)
	if body["message_id"] != "m1" || r["status"] != "done" || r["bot_id"] != "root" || r["project_id"] != "p1" {
		t.Fatalf("record = %v", r)
	}
	a := r["attempts"].([]any)[0].(map[string]any)
	if a["text"] != "full text" || a["has_text"] != true {
		t.Fatalf("single record must carry attempt text: %v", a)
	}
	if r["source"] != "Hello there, this message needs a translation." {
		t.Fatalf("source = %v", r["source"])
	}
}

func TestTranslateRecordIsNullWithoutACacheFileAndNotFoundForAnUnknownMessage(t *testing.T) {
	_, _, h := serve(t, "other")
	rec := get(h, "/api/messages/m2/translate-record", user)
	if rec.Code != http.StatusOK || decode(t, rec)["record"] != nil {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	miss := get(h, "/api/messages/nope/translate-record", user)
	if miss.Code != http.StatusNotFound || miss.Body.String() != `{"error":"not_found","what":"message"}` {
		t.Fatalf("status %d body %q", miss.Code, miss.Body.String())
	}
}

func TestTranslateRecordIsUserOnly(t *testing.T) {
	_, sp, h := serve(t, "other")
	rec := get(h, "/api/messages/m1/translate-record", root)
	if rec.Code != http.StatusForbidden || rec.Body.String() != `{"error":"forbidden","reason":"user_only"}` {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	if len(sp.Seen()) != 0 {
		t.Fatal("a rejected bot must not be proxied")
	}
}

func seedRecords(t *testing.T, dir string) {
	t.Helper()
	writeCache(t, dir, "x1", "one", `{"translation":"一","model":"m","prompt_version":"4","translated_at":"2026-11-21T01:00:00.000Z","message_id":"x1","project_id":"p1","attempt_log":[{"model":"m","text":"keep me out of the list"}]}`)
	writeCache(t, dir, "x2", "two", `{"translation":"二","model":"m","prompt_version":"4","translated_at":"2026-11-21T03:00:00.000Z","message_id":"x2","project_id":"p1","attempt_log":[{"model":"a"},{"model":"m"}]}`)
	writeCache(t, dir, "x3", "three", `{"translation":"","model":"m","prompt_version":"4","rejected":"untranslated","rejected_at":"2026-11-21T02:00:00.000Z","rejected_translation":"three","message_id":"x3","project_id":"p2","reject_detail":{"check":"untranslated","src_latin":30,"src_cjk":0,"reply_latin":30,"reply_cjk":0,"identical":true,"models":["m"],"attempts":1}}`)
}

func recordIDs(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var out []string
	for _, r := range decode(t, rec)["records"].([]any) {
		out = append(out, r.(map[string]any)["message_id"].(string))
	}
	return out
}

func TestTranslateRecordsOrdersPagesFiltersAndStripsAttemptText(t *testing.T) {
	dir, _, h := serve(t, "other")
	seedRecords(t, dir)
	all := get(h, "/api/translate-records", user)
	if got := recordIDs(t, all); !reflect.DeepEqual(got, []string{"x2", "x3", "x1"}) {
		t.Fatalf("order = %v", got)
	}
	last := decode(t, all)["records"].([]any)[2].(map[string]any)
	if _, has := last["attempts"].([]any)[0].(map[string]any)["text"]; has {
		t.Fatal("the list must not carry attempt text")
	}

	page := get(h, "/api/translate-records?limit=1", user)
	pm := decode(t, page)
	if got := recordIDs(t, page); !reflect.DeepEqual(got, []string{"x2"}) || pm["next_before"] != "2026-11-21T03:00:00.000Z" {
		t.Fatalf("page 1 = %v next = %v", got, pm["next_before"])
	}
	next := get(h, "/api/translate-records?limit=1&before=2026-11-21T03:00:00.000Z", user)
	if got := recordIDs(t, next); !reflect.DeepEqual(got, []string{"x3"}) {
		t.Fatalf("page 2 = %v", got)
	}

	if got := recordIDs(t, get(h, "/api/translate-records?filter=retried", user)); !reflect.DeepEqual(got, []string{"x2"}) {
		t.Fatalf("retried = %v", got)
	}
	if got := recordIDs(t, get(h, "/api/translate-records?filter=rejected", user)); !reflect.DeepEqual(got, []string{"x3"}) {
		t.Fatalf("rejected = %v", got)
	}
	if got := recordIDs(t, get(h, "/api/translate-records?project_id=p1", user)); !reflect.DeepEqual(got, []string{"x2", "x1"}) {
		t.Fatalf("project = %v", got)
	}
	if rec := get(h, "/api/translate-records", root); rec.Code != http.StatusForbidden {
		t.Fatalf("bot status %d", rec.Code)
	}
}

func TestTranslateRecordsWithABadLimitIsRejectedByGo(t *testing.T) {
	dir, sp, h := serve(t, "other")
	seedRecords(t, dir)
	rec := get(h, "/api/translate-records?limit=abc", user)
	if rec.Code != http.StatusBadRequest || len(sp.Seen()) != 0 {
		t.Fatalf("status %d hits %d; Go owns the error body for a bad query", rec.Code, len(sp.Seen()))
	}
	if rec.Body.String() != `{"error":"bad_request","message":"Failed to deserialize query string: limit: invalid digit found in string"}` {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestTranslateRecordsWithNoCacheDirIsEmpty(t *testing.T) {
	_, _, h := serve(t, "other")
	rec := get(h, "/api/translate-records", user)
	if !strings.Contains(rec.Body.String(), `"records":[]`) || !strings.Contains(rec.Body.String(), `"next_before":null`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestLiveReadOnlySmoke(t *testing.T) {
	dir := os.Getenv("AM_GO_LIVE_DATA_DIR")
	if dir == "" {
		t.Skip("set AM_GO_LIVE_DATA_DIR to a copy of a real data dir to run the live read-only smoke")
	}
	token, err := auth.LoadUIToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := deps.Deps{DataDir: dir, UIToken: auth.Fixed(token)}
	ro, err := openRO(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.DB = ro
	sp := depstest.Live(t, st)
	rec := get(routes.Handler(sp), "/api/release-triage", map[string]string{"X-AM-Token": token})
	if rec.Code != http.StatusOK || len(sp.Seen()) != 0 {
		t.Fatalf("status %d hits %d", rec.Code, len(sp.Seen()))
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatal("body is not JSON")
	}
}

func TestTranslateRecordPathUTF8AfterAuthorization(t *testing.T) {
	_, sp, h := serve(t, "other")
	path := "/api/messages/%FF/translate-record"
	rec := get(h, path, user)
	if rec.Code != http.StatusBadRequest || decode(t, rec)["message"] != "Invalid URL: Invalid UTF-8 in `id`" {
		t.Fatalf("user: %d %s", rec.Code, rec.Body.String())
	}
	if rec := get(h, path, root); rec.Code != http.StatusForbidden || len(sp.Seen()) != 0 {
		t.Fatalf("bot: %d %s, forwarded %d", rec.Code, rec.Body.String(), len(sp.Seen()))
	}
}
