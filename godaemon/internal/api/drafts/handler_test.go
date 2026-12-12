package drafts

import (
	"database/sql"
	"encoding/json"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c7"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const token = "ui-test-token"

const seed = `
INSERT INTO projects(id,path,label,created_at) VALUES('p1','/p1','p1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','tok','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b2','p1','b2','claude','tok2','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('keep','p1','keep','claude','tok3','t');`

type fx struct {
	t         *testing.T
	dir       string
	handler   http.Handler
	events    *[]map[string]any
	forwarded *[]string
}

func setup(t *testing.T) fx {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	t.Setenv("AM_GO_P2_GROUPS", "drafts")
	events := &[]map[string]any{}
	forwarded := &[]string{}
	rust := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev map[string]any
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			t.Error(err)
		}
		*events = append(*events, ev)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(rust.Close)
	emitter, err := deps.NewEmitter(rust.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	deps.SetEmitter(emitter)
	t.Cleanup(func() { deps.SetEmitter(nil) })
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		body, _ := io.ReadAll(r.Body)
		*forwarded = append(*forwarded, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	return fx{t, dir, routes.Handler(http.NotFoundHandler()), events, forwarded}
}

func (f fx) request(method, path, body string, headers ...string) (int, map[string]any) {
	f.t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AM-Token", token)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (f fx) put(key, text, client string) (int, map[string]any) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]string{"text": text, "client_id": client})
	return f.request("PUT", "/api/drafts/"+url.PathEscape(key), string(body))
}

func (f fx) ok(key, text, client string, rev float64) {
	f.t.Helper()
	code, out := f.put(key, text, client)
	if code != 200 || out["rev"] != rev || out["key"] != key || len(out) != 3 {
		f.t.Fatalf("PUT %s %q = %d %v, want rev %v", key, text, code, out, rev)
	}
}

func (f fx) gone(key, text string) {
	f.t.Helper()
	code, out := f.put(key, text, "c")
	if want := (map[string]any{"error": "draft_target_gone", "key": key}); code != 404 || !reflect.DeepEqual(out, want) {
		f.t.Fatalf("PUT %s = %d %v, want 404 %v", key, code, out, want)
	}
}

func (f fx) listed() map[string]string {
	f.t.Helper()
	code, out := f.request("GET", "/api/drafts", "")
	if code != 200 {
		f.t.Fatalf("GET = %d %v", code, out)
	}
	m := map[string]string{}
	for _, d := range out["drafts"].([]any) {
		v := d.(map[string]any)
		if v["updated_at"] == "" {
			f.t.Fatal("missing updated_at")
		}
		m[v["key"].(string)] = v["text"].(string)
	}
	return m
}

func (f fx) row(key string) (d draft, found bool) {
	f.t.Helper()
	err := deps.DB().QueryRow("SELECT key,text,rev,updated_at FROM composer_drafts WHERE key=?", key).Scan(&d.Key, &d.Text, &d.Rev, &d.UpdatedAt)
	if err != nil && err != sql.ErrNoRows {
		f.t.Fatal(err)
	}
	return d, err == nil
}

func (f fx) take() []map[string]any {
	out := *f.events
	*f.events = nil
	return out
}

func (f fx) event(key, text string, rev float64, client string) {
	f.t.Helper()
	evs := f.take()
	if len(evs) != 1 || evs[0]["kind"] != "draft_updated" {
		f.t.Fatalf("events = %v, want one draft_updated", evs)
	}
	p := evs[0]["payload"].(map[string]any)
	d, _ := f.row(key)
	updatedAt := p["updated_at"]
	delete(p, "updated_at")
	if want := (map[string]any{"key": key, "text": text, "rev": rev, "client_id": client}); !reflect.DeepEqual(p, want) || updatedAt == "" || (d.Text == text && updatedAt != d.UpdatedAt) {
		f.t.Fatalf("payload = %v at %v, want %v", p, updatedAt, want)
	}
}

func (f fx) exec(query string) {
	f.t.Helper()
	w, err := sql.Open("sqlite", "file:"+db.Path(f.dir)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		f.t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.Exec(query); err != nil {
		f.t.Fatal(err)
	}
}

func TestShellKeysTakeHostAndPaneAndNothingElse(t *testing.T) {
	for _, good := range []string{"shell:local/w1:p9", "shell:mac_builder/ws-0:p1", "shell:build.host_1/w1:p2"} {
		if !validKey(good) {
			t.Errorf("%q must be valid", good)
		}
	}
	for _, bad := range []string{"shell:", "shell:local", "shell:/w1:p1", "shell:local/", "shell:a/b/c", "shell:a b/c", "shell:é/c", "shell:h/" + strings.Repeat("p", 200)} {
		if validKey(bad) {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

func TestKeyValidationOnlyTakesTheTwoWebPrefixes(t *testing.T) {
	if !validKey("bot:01HZX") || !validKey("group:p-1.a_b") {
		t.Fatal("web keys must be valid")
	}
	for _, bad := range []string{"", "bot:", "group:", "bot", "x:1", "bot:a b", "bot:a/b", "bot:a:b", "BOT:1", "bot:é", "bot:" + strings.Repeat("a", 200)} {
		if validKey(bad) {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

func TestEncodedShellKeyReachesTheHandlerAsOneSegment(t *testing.T) {
	f := setup(t)
	code, out := f.request("PUT", "/api/drafts/shell%3Alocal%2Fw1%3Ap9", `{"text":"git log","client_id":"c"}`)
	if code != 200 || out["key"] != "shell:local/w1:p9" {
		t.Fatalf("%d %v", code, out)
	}
	if got := f.listed(); !reflect.DeepEqual(got, map[string]string{"shell:local/w1:p9": "git log"}) {
		t.Fatal(got)
	}
}

func TestClearingAShellDraftLeavesTheOtherPane(t *testing.T) {
	f := setup(t)
	f.ok("shell:local/w1:p9", "git log", "c", 1)
	f.ok("shell:local/w1:p8", "ls", "c", 1)
	f.take()
	f.ok("shell:local/w1:p9", "", "", 2)
	f.event("shell:local/w1:p9", "", 2, "")
	if got := f.listed(); !reflect.DeepEqual(got, map[string]string{"shell:local/w1:p8": "ls"}) {
		t.Fatal(got)
	}
}

func TestPutBumpsRevPerKeyAndGetListsOnlyNonEmpty(t *testing.T) {
	f := setup(t)
	f.ok("bot:b1", "hello", "c1", 1)
	f.ok("bot:b1", "hello world", "c1", 2)
	f.ok("group:p1", "g", "c1", 1)
	if got := f.listed(); !reflect.DeepEqual(got, map[string]string{"bot:b1": "hello world", "group:p1": "g"}) {
		t.Fatal(got)
	}
}

func TestEmptyTextDeletesButKeepsRevMonotonic(t *testing.T) {
	f := setup(t)
	f.ok("bot:b1", "abc", "c1", 1)
	f.ok("bot:b1", "", "c1", 2)
	if got := f.listed(); len(got) != 0 {
		t.Fatal(got)
	}
	f.ok("bot:b1", "again", "c1", 3)
	code, out := f.put("bot:nope", "", "c1")
	if want := (map[string]any{"key": "bot:nope", "rev": 0.0, "updated_at": nil}); code != 200 || !reflect.DeepEqual(out, want) {
		t.Fatalf("%d %v", code, out)
	}
	if _, found := f.row("bot:nope"); found {
		t.Fatal("nothing to delete, nothing written")
	}
}

func TestPutReportsTheVersionThisWriteProducedNotALaterWriters(t *testing.T) {
	f := setup(t)
	f.exec("CREATE TRIGGER am_test_other_writer AFTER INSERT ON composer_drafts WHEN NEW.text = 'mine' BEGIN UPDATE composer_drafts SET text = 'theirs', rev = rev + 1 WHERE key = NEW.key; END")
	f.ok("bot:b1", "mine", "tab-1", 1)
	f.event("bot:b1", "mine", 1, "tab-1")
	if d, _ := f.row("bot:b1"); d.Text != "theirs" || d.Rev != 2 {
		t.Fatal(d)
	}
}

func TestUnchangedPutCannotReportAnotherWritersVersion(t *testing.T) {
	f := setup(t)
	f.ok("bot:b1", "same", "c", 1)
	var otherErr error
	hit := false
	afterNoop = func() {
		hit = true
		other, err := sql.Open("sqlite", "file:"+db.Path(f.dir)+"?_pragma=busy_timeout(0)")
		if err != nil {
			t.Error(err)
			return
		}
		defer other.Close()
		_, otherErr = other.Exec("UPDATE composer_drafts SET text = 'theirs', rev = rev + 1 WHERE key = 'bot:b1'")
	}
	t.Cleanup(func() { afterNoop = func() {} })
	f.ok("bot:b1", "same", "c", 1)
	if !hit || db.SQLiteCode(otherErr) != db.SQLiteBusy {
		t.Fatalf("hit=%v other writer error = %v, want SQLITE_BUSY", hit, otherErr)
	}
	if d, _ := f.row("bot:b1"); d.Text != "same" || d.Rev != 1 {
		t.Fatal(d)
	}
}

func TestPutPushesDraftUpdatedWithClientIDAndSkipsUnchanged(t *testing.T) {
	f := setup(t)
	f.ok("bot:b1", "abc", "tab-1", 1)
	f.event("bot:b1", "abc", 1, "tab-1")
	f.ok("bot:b1", "abc", "tab-2", 1)
	if evs := f.take(); len(evs) != 0 {
		t.Fatal(evs)
	}
	f.ok("bot:b1", "", "tab-2", 2)
	f.event("bot:b1", "", 2, "tab-2")
}

func TestPutRejectsBadKeyAndOversizedText(t *testing.T) {
	f := setup(t)
	for _, key := range []string{"x:1", "bot:", "bot:a b"} {
		code, out := f.put(key, "x", "c")
		if code != 400 || out["error"] != "bad_draft_key" || out["message"] != "key must be bot:<id>, group:<id> or shell:<host>/<pane>" {
			t.Fatalf("%s = %d %v", key, code, out)
		}
	}
	code, out := f.put("bot:b1", strings.Repeat("a", maxTextBytes+1), "c")
	if code != 400 || out["error"] != "draft_too_large" || out["max_bytes"] != float64(maxTextBytes) {
		t.Fatalf("%d %v", code, out)
	}
	f.ok("bot:b1", strings.Repeat("a", maxTextBytes), "c", 1)
	code, out = f.put("bot:b1", "x", strings.Repeat("c", 65))
	if code != 400 || out["error"] != "bad_request" || out["message"] != "client_id too long" {
		t.Fatalf("%d %v", code, out)
	}
	if got := f.listed(); len(got) != 1 {
		t.Fatal("rejected writes leave nothing behind")
	}
}

func TestClearingDraftsAnnouncesOnlyThoseThatHadText(t *testing.T) {
	f := setup(t)
	f.ok("bot:b1", "a", "c", 1)
	f.ok("group:p1", "g", "c", 1)
	f.ok("bot:keep", "k", "c", 1)
	f.ok("bot:b2", "x", "c", 1)
	f.ok("bot:b2", "", "c", 2)
	f.take()
	f.ok("bot:b1", "", "", 2)
	f.ok("group:p1", "", "", 2)
	f.ok("bot:b2", "", "", 2)
	if code, _ := f.put("bot:never", "", ""); code != 200 {
		t.Fatal(code)
	}
	evs := f.take()
	if len(evs) != 2 {
		t.Fatal(evs)
	}
	if got := f.listed(); !reflect.DeepEqual(got, map[string]string{"bot:keep": "k"}) {
		t.Fatal(got)
	}
	f.ok("bot:b1", "back", "c", 3)
}

func TestLatePutAfterTheBotIsDeletedDoesNotResurrectItsDraft(t *testing.T) {
	f := setup(t)
	f.ok("bot:b1", "abc", "c", 1)
	f.exec("UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	f.ok("bot:b1", "", "", 2)
	f.take()
	f.gone("bot:b1", "late old draft")
	if len(f.take()) != 0 || len(f.listed()) != 0 {
		t.Fatal("a rejected write announces and writes nothing")
	}
	if d, _ := f.row("bot:b1"); d.Text != "" || d.Rev != 2 {
		t.Fatal(d)
	}
	f.ok("bot:b1", "", "c", 2)
}

func TestLatePutAfterTheProjectIsDeletedDoesNotResurrectGroupOrBotDrafts(t *testing.T) {
	f := setup(t)
	f.ok("group:p1", "g", "c", 1)
	f.ok("bot:b1", "x", "c", 1)
	f.exec("UPDATE projects SET deleted_at = 't' WHERE id = 'p1'")
	f.ok("group:p1", "", "", 2)
	f.ok("bot:b1", "", "", 2)
	f.gone("group:p1", "late")
	f.gone("bot:b1", "late")
	if len(f.listed()) != 0 {
		t.Fatal("resurrected")
	}
}

func TestRestoredBotTakesNewDraftsWithRevContinuing(t *testing.T) {
	f := setup(t)
	f.ok("bot:b1", "abc", "c", 1)
	f.exec("UPDATE bots SET deleted_at = 't' WHERE id = 'b1'")
	f.ok("bot:b1", "", "", 2)
	f.exec("UPDATE bots SET deleted_at = NULL WHERE id = 'b1'")
	f.ok("bot:b1", "back", "c", 3)
	if f.listed()["bot:b1"] != "back" {
		t.Fatal(f.listed())
	}
}

func TestForwardsWhatGoCannotReproduceAndWritesNothing(t *testing.T) {
	f := setup(t)
	const good = `{"text":"x"}`
	check := func(name, path, body string, headers ...string) {
		t.Helper()
		before := len(*f.forwarded)
		code, _ := f.request("PUT", path, body, headers...)
		if code != http.StatusTeapot || len(*f.forwarded) != before+1 || (*f.forwarded)[before] != "PUT "+path+" "+body {
			t.Fatalf("%s: code %d forwarded %v", name, code, (*f.forwarded)[before:])
		}
	}
	answered := func(name, path, body string, status int, headers ...string) {
		t.Helper()
		if code, out := f.request("PUT", path, body, headers...); code != status || len(*f.forwarded) != 0 {
			t.Fatalf("%s: code %d %v forwarded %v, want %d", name, code, out, *f.forwarded, status)
		}
	}
	for name, c := range map[string]struct {
		body   string
		status int
	}{
		"missing text": {`{}`, 422}, "null text": {`{"text":null}`, 422}, "null client": {`{"text":"x","client_id":null}`, 422},
		"number": {`{"text":1}`, 422}, "duplicate": {`{"text":"x","text":"y"}`, 422},
		"broken": {`{`, 400}, "huge": {`{"text":"` + strings.Repeat("a", 2<<20) + `"}`, 413},
	} {
		answered(name, "/api/drafts/bot:b1", c.body, c.status)
	}
	answered("content type", "/api/drafts/bot:b1", good, 415, "Content-Type", "text/plain")
	answered("non utf8 key", "/api/drafts/bot:%ff", good, 400)
	check("bot caller", "/api/drafts/bot:b1", good, "X-AM-Token", "", "X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "tok")
	deps.SetEmitter(nil)
	check("no emitter", "/api/drafts/bot:b1", good)
	t.Setenv("AM_GO_P2_GROUPS", "lineage")
	check("group off", "/api/drafts/bot:b1", good)
	if len(f.listed()) != 0 {
		t.Fatal("forwarded and refused requests must not write")
	}
}

func TestBrowserWriteWithOriginIsServedByGo(t *testing.T) {
	f := setup(t)
	code, out := f.request("PUT", "/api/drafts/bot:b1", `{"text":"x"}`, "Origin", "http://127.0.0.1:7788")
	if code != 200 || len(*f.forwarded) != 0 {
		t.Fatal(code, out, *f.forwarded)
	}
}

func TestEmitFailureKeepsTheCommit(t *testing.T) {
	f := setup(t)
	dead, err := deps.NewEmitter("http://127.0.0.1:1", "secret")
	if err != nil {
		t.Fatal(err)
	}
	deps.SetEmitter(dead)
	f.ok("bot:b1", "kept", "c", 1)
	if d, _ := f.row("bot:b1"); d.Text != "kept" {
		t.Fatal(d)
	}
}
