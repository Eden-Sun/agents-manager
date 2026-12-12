package readmarks_test

import (
	"database/sql"
	"encoding/json"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/readmarks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const token = "ui-test-token"

const seed = `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/test/p','p','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b','p','b','claude','tok','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b2','p','b2','claude','tok2','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c','b','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c2','b2','t');
INSERT INTO turns(id,conversation_id,origin,status,created_at) VALUES('t1','c','web','completed','t'),('t2','c','web','completed','t'),('t3','c','web','completed','t');
INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES
 ('a0-t1','c','t1','assistant','a','hook','2026-09-15T01:00:00.000Z'),('a1-t1','c','t1','assistant','a','hook','2026-09-15T01:00:00.000Z'),
 ('a0-t2','c','t2','assistant','a','hook','2026-09-15T02:00:00.000Z'),('a1-t2','c','t2','assistant','a','hook','2026-09-15T02:00:00.000Z'),
 ('a0-t3','c','t3','assistant','a','hook','2026-09-15T03:00:00.000Z'),('a1-t3','c','t3','assistant','a','hook','2026-09-15T03:00:00.000Z'),
 ('other','c2',NULL,'assistant','a','hook','2026-09-15T02:00:00.000Z');`

type fx struct {
	t       *testing.T
	dir     string
	handler http.Handler
	mu      *sync.Mutex
	events  *[]map[string]any
	sent    *[]string
}

func setup(t *testing.T) fx {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	t.Setenv("AM_GO_P2_GROUPS", "lineage, readmarks")
	f := fx{t: t, dir: dir, mu: &sync.Mutex{}, events: &[]map[string]any{}, sent: &[]string{}}
	rust := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev map[string]any
		_ = json.NewDecoder(r.Body).Decode(&ev)
		f.mu.Lock()
		*f.events = append(*f.events, ev)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(rust.Close)
	emitter, err := deps.NewEmitter(rust.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	deps.SetEmitter(emitter)
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		body, _ := io.ReadAll(r.Body)
		*f.sent = append(*f.sent, r.Method+" "+r.URL.Path+" "+string(body))
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(func() { deps.SetEmitter(nil); deps.Reset() })
	f.handler = routes.Handler(http.NotFoundHandler())
	return f
}

func (f fx) exec(query string, args ...any) {
	f.t.Helper()
	rw, err := sql.Open("sqlite", "file:"+db.Path(f.dir)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		f.t.Fatal(err)
	}
	defer rw.Close()
	if _, err := rw.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f fx) do(bot, body string, headers ...string) (int, map[string]any) {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/bots/"+bot+"/read", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AM-Token", token)
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			r.Header.Del(headers[i])
		} else {
			r.Header.Set(headers[i], headers[i+1])
		}
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (f fx) mark(at, id string) (string, string, float64) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]string{"at": at, "message_id": id})
	code, out := f.do("b", string(body))
	if code != 200 {
		f.t.Fatalf("%s %q: %d %v", at, id, code, out)
	}
	m := out["read_mark"].(map[string]any)
	return m["at"].(string), m["id"].(string), out["unread"].(float64)
}

func (f fx) kinds() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range *f.events {
		out = append(out, e["kind"].(string))
	}
	*f.events = nil
	return strings.Join(out, ",")
}

func (f fx) unread(want float64, why string) {
	f.t.Helper()
	code, out := f.do("b", `{"at":"2000-01-01T00:00:00Z"}`)
	if code != 200 || out["unread"] != want {
		f.t.Fatalf("%s: %d %v, want unread %v", why, code, out, want)
	}
}

func TestOneSharedMarkCountsTurnsAfterItAndNeverMovesBack(t *testing.T) {
	f := setup(t)
	f.unread(3, "an ancient mark leaves every turn unread")
	if _, _, n := f.mark("2026-09-15T02:00:00.000Z", "a0-t2"); n != 2 {
		t.Fatal("a1-t2 + t3", n)
	}
	if _, _, n := f.mark("2026-09-15T02:00:00.000Z", "a1-t2"); n != 1 {
		t.Fatal("only t3", n)
	}
	if at, _, _ := f.mark("2026-09-15T01:00:00.000Z", "a1-t1"); at != "2026-09-15T02:00:00.000Z" {
		t.Fatal("older mark moved back", at)
	}
	if _, _, n := f.mark("2026-09-15T03:00:01.000Z", ""); n != 0 {
		t.Fatal(n)
	}
}

func TestOnlyAnAdvancingMarkIsBroadcastButEveryReadReachesWebPush(t *testing.T) {
	f := setup(t)
	for _, step := range []struct{ at, id, want, why string }{
		{"2026-09-15T02:00:00.000Z", "a0-t2", "bot_read_seen,bot_read", "new row"},
		{"2026-09-15T02:00:00.000Z", "a0-t2", "bot_read_seen", "same mark"},
		{"2026-09-15T01:00:00.000Z", "a1-t1", "bot_read_seen", "older"},
		{"2026-09-15T02:00:00.000Z", "a1-t2", "bot_read_seen,bot_read", "same time, later message"},
		{"2026-09-15T02:00:00.000Z", "a0-t2", "bot_read_seen", "same time, earlier message"},
	} {
		f.mark(step.at, step.id)
		if got := f.kinds(); got != step.want {
			t.Fatalf("%s: %q want %q", step.why, got, step.want)
		}
	}
}

func TestTheBroadcastPayloadIsTheResponseBody(t *testing.T) {
	f := setup(t)
	_, out := f.do("b", `{"message_id":"a0-t3"}`)
	events := *f.events
	if len(events) != 2 {
		t.Fatal(events)
	}
	want, _ := json.Marshal(out)
	got, _ := json.Marshal(events[1]["payload"])
	if string(want) != string(got) {
		t.Fatalf("%s != %s", got, want)
	}
	m := out["read_mark"].(map[string]any)
	if m["at"] != "2026-09-15T03:00:00.000Z" || m["seq"] == nil || out["bot_id"] != "b" {
		t.Fatal(out)
	}
	if seen := events[0]["payload"].(map[string]any); seen["bot_id"] != "b" {
		t.Fatal(seen)
	}
}

func TestOffsetAndPrecisionVariantsOfTheSameInstantCompareEqual(t *testing.T) {
	f := setup(t)
	if at, _, n := f.mark("2026-09-15T10:00:00+08:00", ""); at != "2026-09-15T02:00:00.000Z" || n != 2 {
		t.Fatal(at, n)
	}
	if at, _, n := f.mark("2026-09-15T03:30:00Z", ""); at != "2026-09-15T03:30:00.000Z" || n != 0 {
		t.Fatal(at, n)
	}
	if at, _, _ := f.mark("2026-09-15T11:00:00+08:00", ""); at != "2026-09-15T03:30:00.000Z" {
		t.Fatal(at)
	}
	f.exec("DELETE FROM bot_reads")
	if _, _, n := f.mark("2026-09-15T02:00:00Z", "a0-t2"); n != 2 {
		t.Fatal(n)
	}
	if at, _, n := f.mark("2026-09-15T02:00:00.000999Z", "a0-t2"); at != "2026-09-15T02:00:00.000Z" || n != 2 {
		t.Fatal(at, n)
	}
}

func TestAFutureMarkIsClampedSoLaterMessagesStillCount(t *testing.T) {
	f := setup(t)
	before := db.Now()
	at, _, n := f.mark("2099-01-01T00:00:00Z", "")
	if at < before || at > db.Now() || n != 0 {
		t.Fatal(at, n)
	}
	later := time.Now().Add(5 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	f.exec("INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES('late','c','assistant','a','hook',?)", later)
	f.unread(1, "a clamped mark does not swallow later messages")
}

func TestRefusalsMatchRustAndStoreNothing(t *testing.T) {
	f := setup(t)
	odd := "message_id must be a message id (at most 64 characters of A-Z a-z 0-9 - _ : .)"
	foreign := "message_id must identify a message in this bot's conversation"
	for body, want := range map[string]string{
		`{"message_id":"` + strings.Repeat("x", 5000) + `"}`: odd,
		`{"message_id":"a\nb"}`:                              odd,
		`{"message_id":"id with space"}`:                     odd,
		`{"message_id":"\u001b[0m"}`:                         odd,
		`{"message_id":"other"}`:                             foreign,
		`{"message_id":"unknown-message"}`:                   foreign,
		`{"at":"2026-09-15T03:00:01Z","message_id":"a0-t3"}`: "at must match the message identified by message_id",
	} {
		code, out := f.do("b", body)
		if code != 400 || out["error"] != "bad_request" || out["message"] != want {
			t.Fatal(body[:20], code, out)
		}
	}
	if code, out := f.do("nobody", `{"message_id":"bad id"}`); code != 404 || out["what"] != "bot" || out["error"] != "not_found" {
		t.Fatal(code, out)
	}
	if got := f.kinds(); got != "" || len(*f.sent) != 0 {
		t.Fatal(got, *f.sent)
	}
	if _, out := f.do("b", `{"at":"2000-01-01T00:00:00Z"}`); out["read_mark"].(map[string]any)["at"] != "2000-01-01T00:00:00.000Z" {
		t.Fatal("a refused request stored a mark", out)
	}
}

func TestSameTimestampMarksFollowInsertOrderWhenIDsSortBackwards(t *testing.T) {
	f := setup(t)
	at := "2026-10-02T12:00:00.000Z"
	for _, id := range []string{"z-earlier", "a-later"} {
		f.exec("INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES(?,'c','assistant','a','hook',?)", id, at)
	}
	if _, id, n := f.mark(at, "z-earlier"); id != "z-earlier" || n != 1 {
		t.Fatal(id, n)
	}
	if _, id, n := f.mark(at, "a-later"); id != "a-later" || n != 0 {
		t.Fatal(id, n)
	}
}

func TestExpertRelayAndChildNoticeTurnsAreCountedLikeRust(t *testing.T) {
	f := setup(t)
	for _, turn := range []string{"t4", "t5"} {
		f.exec("INSERT INTO turns(id,conversation_id,origin,status,created_at) VALUES(?,'c','web','completed','t')", turn)
		f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES(?,'c',?,'user','relay','web','daemon','2026-09-15T05:00:00.000Z')", "r-"+turn, turn)
		f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,'c',?,'assistant','a','hook','2026-09-15T05:00:00.000Z')", "a-"+turn, turn)
	}
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('s-t5','c','t5','user','補話','web','2026-09-15T05:00:00.000Z')")
	f.unread(5, "plain project")
	f.exec("UPDATE projects SET mode='expert'")
	f.unread(4, "expert project")
	f.exec("UPDATE bots SET role='manager' WHERE id='b'")
	f.unread(5, "manager")
	for turn, crid := range map[string]string{"cd": "child-done:kid:t1", "cb": "child-blocked:kid:1:ff", "kw": "keep-warm:x"} {
		f.exec("INSERT INTO turns(id,conversation_id,origin,status,client_request_id,created_at) VALUES(?,'c','web','completed',?,'t')", turn, crid)
		f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,'c',?,'assistant','ok','hook','2026-09-15T06:00:00.000Z')", "a-"+turn, turn)
	}
	f.unread(5, "notice turns")
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('u-cd','c','cd','user','順便看一下','web','2026-09-15T06:00:00.000Z')")
	f.unread(6, "user supplement")
	f.exec("UPDATE bots SET deleted_at='t' WHERE id='b'")
	f.unread(6, "a soft-deleted bot is still counted one at a time")
}

func TestTheUnreadQuerySeeksMessagesInsteadOfScanningThem(t *testing.T) {
	f := setup(t)
	ro := deps.Current().DB
	rows, err := ro.Query("EXPLAIN QUERY PLAN "+readmarks.UnreadOneSQL, "b")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	all := strings.Join(plan, "\n")
	if !strings.Contains(all, "SEARCH m USING COVERING INDEX messages_assistant_unread (conversation_id=? AND created_at>") || strings.Contains(all, "SCAN m") {
		t.Fatal(all, f.dir)
	}
}

func TestWhatGoCannotReproduceIsForwardedUntouched(t *testing.T) {
	f := setup(t)
	for _, c := range []struct {
		body    string
		status  int
		headers []string
	}{
		{`{"at":"yesterday"}`, 400, nil},
		{`{"at":" 2026-09-15T02:00:00Z"}`, 400, nil},
		{`{"at":"2026-02-30T02:00:00Z"}`, 400, nil},
		{`{"at":1}`, 422, nil},
		{``, 400, nil},
		{`{}`, 415, []string{"Content-Type", "text/plain"}},
	} {
		code, _ := f.do("b", c.body, c.headers...)
		if code != c.status || len(*f.sent) != 0 {
			t.Fatal(c, code, *f.sent)
		}
	}
	code, _ := f.do("b", `{}`, "X-AM-Token", "", "X-AM-Bot-Id", "b", "X-AM-Bot-Token", "tok")
	if code != http.StatusTeapot || len(*f.sent) != 1 || (*f.sent)[0] != "POST /api/bots/b/read {}" {
		t.Fatal(code, *f.sent)
	}
	if got := f.kinds(); got != "" {
		t.Fatal(got)
	}
}

func TestNoContentTypeMeansNoBodyAndTheMarkIsNow(t *testing.T) {
	f := setup(t)
	code, out := f.do("b", `garbage`, "Content-Type", "")
	if code != 200 || out["unread"] != 0.0 || out["read_mark"].(map[string]any)["id"] != "" || len(*f.sent) != 0 {
		t.Fatal(code, out, *f.sent)
	}
}

func TestTheRouteStaysOnRustWithoutTheSwitchOrAnEmitter(t *testing.T) {
	f := setup(t)
	deps.SetEmitter(nil)
	if code, _ := f.do("b", `{}`); code != http.StatusTeapot {
		t.Fatal("no emitter", code)
	}
	t.Setenv("AM_GO_P2_GROUPS", "lineage")
	emitter, _ := deps.NewEmitter("http://127.0.0.1:1", "secret")
	deps.SetEmitter(emitter)
	if code, _ := f.do("b", `{}`); code != http.StatusTeapot {
		t.Fatal("group off", code)
	}
}
