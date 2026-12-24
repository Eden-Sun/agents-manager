package lineage_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/lineage"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/projects"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const token = "ui-test-token"

const seed = `
INSERT INTO projects(id,path,label,created_at,mode) VALUES('p1','/test/p1','p1','t','expert');
INSERT INTO projects(id,path,label,created_at,deleted_at) VALUES('gone','/test/gone','gone','t','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role) VALUES('mgr','p1','mgr','claude','tok','t','manager');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,identity) VALUES('cx','p1','cx','codex','tok2','t','co9');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,identity) VALUES('cy','p1','cy','codex','tok3','t','shellonly');
INSERT INTO runs(id,bot_id,state,native_session_id,started_at) VALUES('r1','cx','exited','roll-1','t');
INSERT INTO runs(id,bot_id,state,native_session_id,started_at) VALUES('r2','cy','exited','roll-2','t');
INSERT INTO projects(id,path,label,created_at,mode) VALUES('p2','/test/p2','p2','t','expert');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('o2','p2','o2','codex','tok4','t');
INSERT INTO runs(id,bot_id,state,native_session_id,started_at) VALUES('r9','o2','exited','roll-9','t');`

type fx struct {
	t         *testing.T
	dir       string
	handler   http.Handler
	forwarded *depstest.Unhandled
}

func setup(t *testing.T) fx {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	unhandled := depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(token)})
	return fx{t, dir, routes.Handler(http.NotFoundHandler()), unhandled}
}

func (f fx) do(method, path, body string, headers ...string) (int, map[string]any, http.Header) {
	f.t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1/api/projects/"+path, strings.NewReader(body))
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
	return w.Code, out, w.Header()
}

func (f fx) ok(method, path, body string) map[string]any {
	f.t.Helper()
	code, out, _ := f.do(method, path, body)
	if code != 200 {
		f.t.Fatalf("%s %s %s = %d %v", method, path, body, code, out)
	}
	return out
}

func (f fx) fails(method, path, body string, status int, reason string) map[string]any {
	f.t.Helper()
	code, out, _ := f.do(method, path, body)
	if code != status || out["reason"] != reason {
		f.t.Fatalf("%s %s %s = %d %v, want %d %s", method, path, body, code, out, status, reason)
	}
	return out
}

func (f fx) count() (n int) {
	f.t.Helper()
	ro := deps.DB()
	if err := ro.QueryRow("SELECT (SELECT COUNT(*) FROM lineage_sessions)+(SELECT COUNT(*) FROM lineage_claims)").Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func at(v map[string]any, path string) any {
	var cur any = v
	for _, k := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}
	return cur
}

func want(t *testing.T, v map[string]any, pairs ...any) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if got := at(v, pairs[i].(string)); got != pairs[i+1] {
			t.Fatalf("%s = %v, want %v in %v", pairs[i], got, pairs[i+1], v)
		}
	}
}

func TestUserRegistersAdvancesAndRetires(t *testing.T) {
	f := setup(t)
	first := f.ok("POST", "p1/lineage/advance", `{"line":"web","session_id":"sess-1","head_sha":"0B43A28E4","summary":" seed\n checkpoint "}`)
	want(t, first, "session.state", "checkpoint", "session.head_sha", "0b43a28e4", "session.summary", "seed checkpoint", "session.role", "worker", "session.kind", "codex", "session.project_id", "p1", "retired", nil)
	if _, has := first["retired"]; !has {
		t.Fatal("retired must be present as null")
	}
	if _, has := first["claim"]; has {
		t.Fatal("claim must be omitted")
	}
	active := f.ok("POST", "p1/lineage", `{"line":"web","session_id":"sess-2","parent_session_id":"sess-1","role":"worker","kind":"codex","context_tokens":208169,"last_api_at":"2026-10-24T01:25:32Z"}`)
	want(t, active, "session.state", "active", "session.context_tokens", float64(208169))
	f.fails("POST", "p1/lineage", `{"line":"web","session_id":"sess-2"}`, 409, "lineage_session_exists")
	moved := f.ok("POST", "p1/lineage/advance", `{"line":"web","session_id":"sess-2"}`)
	want(t, moved, "session.state", "checkpoint", "retired.session_id", "sess-1", "retired.state", "retired")
	f.ok("POST", "p1/lineage/advance", `{"line":"quota","session_id":"q-1","role":"thinker"}`)
	f.fails("POST", "p1/lineage/advance", `{"line":"web","session_id":"q-1"}`, 409, "lineage_line_mismatch")
	want(t, f.ok("POST", "p1/lineage/retire", `{"session_id":"sess-2"}`), "session.state", "retired")
	f.fails("POST", "p1/lineage/retire", `{"session_id":"nope"}`, 404, "lineage_session_not_found")
	if len(f.forwarded.Seen()) != 0 {
		t.Fatal(f.forwarded.Seen())
	}
}

func TestClaimAbandonAndVersionedAdvance(t *testing.T) {
	f := setup(t)
	f.fails("POST", "p1/lineage/claim", `{"line":"web","mode":"resume"}`, 404, "lineage_checkpoint_not_found")
	f.ok("POST", "p1/lineage/advance", `{"line":"web","session_id":"s1","head_sha":"aaaaaaa"}`)
	c1 := f.ok("POST", "p1/lineage/claim", `{"line":"web","mode":"resume","backup_session_id":"bak-1"}`)
	want(t, c1, "claim.holder_bot_id", nil, "checkpoint.session_id", "s1")
	id := at(c1, "claim.id").(string)
	busy := f.fails("POST", "p1/lineage/claim", `{"line":"web","mode":"resume"}`, 409, "lineage_line_busy")
	want(t, busy, "claim.id", id, "error", "conflict")
	f1 := at(f.ok("POST", "p1/lineage/claim", `{"line":"web","mode":"fork"}`), "claim.id").(string)
	f2 := at(f.ok("POST", "p1/lineage/claim", `{"line":"web","mode":"fork","work_session_id":"w2"}`), "claim.id").(string)
	want(t, f.ok("PATCH", "p1/lineage/claim/"+f1, `{"work_session_id":"w1"}`), "claim.work_session_id", "w1")
	want(t, f.ok("POST", "p1/lineage/claim/"+id+"/abandon", ""), "claim.state", "abandoned", "backup_session_id", "bak-1")
	want(t, f.ok("POST", "p1/lineage/claim/"+f2+"/abandon", ""), "backup_session_id", nil)
	f.fails("POST", "p1/lineage/claim/nope/abandon", "", 404, "lineage_claim_not_found")
	c2 := at(f.ok("POST", "p1/lineage/claim", `{"line":"web","mode":"resume"}`), "claim.id").(string)
	adv := f.ok("POST", "p1/lineage/advance", `{"line":"web","claim_id":"`+c2+`","head_sha":"bbbbbbb"}`)
	want(t, adv, "session.session_id", "s1", "claim.state", "advanced", "retired", nil)
	forked := f.ok("POST", "p1/lineage/advance", `{"claim_id":"`+f1+`"}`)
	want(t, forked, "session.session_id", "w1", "retired.session_id", "s1")
	closed := f.fails("POST", "p1/lineage/advance", `{"line":"web","claim_id":"`+f2+`"}`, 409, "lineage_claim_closed")
	want(t, closed, "claim.state", "abandoned")
}

func TestStatsSeeWhatGoWrote(t *testing.T) {
	f := setup(t)
	f.ok("POST", "p1/lineage/advance", `{"line":"web","session_id":"web-s1","input_tokens":100000,"cached_input_tokens":80000,"output_tokens":2000}`)
	f.ok("POST", "p1/lineage", `{"line":"web","session_id":"web-s2","input_tokens":50000,"cached_input_tokens":40000,"output_tokens":1000}`)
	f.ok("POST", "p1/lineage/claim", `{"line":"web","mode":"fork","work_session_id":"web-w1"}`)
	lines := f.ok("GET", "p1/lineage/stats", "")["lines"].([]any)
	web := lines[0].(map[string]any)
	want(t, web, "line", "web", "checkpoint.session_id", "web-s1", "open_claims_count", float64(1), "tokens.input_tokens", float64(150000), "tokens.cached_input_tokens", float64(120000), "tokens.hit_ratio", 0.8)
}

func TestBadFieldsAndMissingProjectsWriteNothing(t *testing.T) {
	f := setup(t)
	for field, body := range map[string]string{
		"line":              `{"line":"ci/ops","session_id":"s"}`,
		"session_id":        `{"line":"web","session_id":"has space"}`,
		"role":              `{"line":"web","session_id":"s","role":"boss"}`,
		"kind":              `{"line":"web","session_id":"s","kind":"claude"}`,
		"parent_session_id": `{"line":"web","session_id":"s","parent_session_id":"s"}`,
		"context_tokens":    `{"line":"web","session_id":"s","context_tokens":-1}`,
		"output_tokens":     `{"line":"web","session_id":"s","output_tokens":-1}`,
		"head_sha":          `{"line":"web","session_id":"s","head_sha":"HEAD"}`,
		"summary":           `{"line":"web","session_id":"s","summary":"` + strings.Repeat("x", 501) + `"}`,
	} {
		for _, path := range []string{"p1/lineage", "p1/lineage/advance"} {
			out := f.fails("POST", path, body, 400, "invalid_lineage_field")
			want(t, out, "field", field, "error", "bad_request")
		}
	}
	for path, c := range map[string][2]string{
		"p1/lineage":        {`{"line":"web","session_id":"s","claim_id":"c"}`, "claim_id"},
		"p1/lineage/retire": {`{"session_id":" "}`, "session_id"},
		"p1/lineage/claim":  {`{"line":"web","mode":"steal"}`, "mode"},
	} {
		want(t, f.fails("POST", path, c[0], 400, "invalid_lineage_field"), "field", c[1])
	}
	for _, p := range []string{"no-such", "gone"} {
		code, out, _ := f.do("POST", p+"/lineage/advance", `{"line":"web","session_id":"s"}`)
		if code != 404 || out["what"] != "project" {
			t.Fatal(code, out)
		}
	}
	if f.count() != 0 || len(f.forwarded.Seen()) != 0 {
		t.Fatal(f.count(), f.forwarded.Seen())
	}
}

func TestWhatGoCannotServeIsRefusedHereOrLeftUnhandled(t *testing.T) {
	f := setup(t)
	good := `{"line":"web","session_id":"s"}`
	cases := []struct {
		path, body string
		status     int
		headers    []string
	}{
		{"p1/lineage/advance", good, 503, []string{"X-AM-Token", "", "X-AM-Child-Spawn-Id", "x", "X-AM-Child-Token", "y"}},
		{"p1/lineage", good, 415, []string{"Content-Type", "text/plain"}},
		{"p1/lineage", `{"line":"web","session_id":"s","state":"checkpoint"}`, 422, nil},
		{"p1/lineage", `{"Line":"web","session_id":"s"}`, 422, nil},
		{"p1/lineage", `{"line":"web","line":"web","session_id":"s"}`, 422, nil},
		{"p1/lineage", `{"line":null,"session_id":"s"}`, 422, nil},
		{"p1/lineage", `{"line":"web","session_id":7}`, 422, nil},
		{"p1/lineage", `{"line":"web","session_id":"s","context_tokens":1.5}`, 422, nil},
		{"p1/lineage", `{"line":"web","session_id":"s","summary":"\ud800"}`, 400, nil},
		{"p1/lineage", good + `{}`, 400, nil},
		{"p1/lineage", `{`, 400, nil},
		{"p1/lineage/claim", `{"line":"web"}`, 422, nil},
		{"p1/lineage/retire", `{}`, 422, nil},
		{"p1/lineage", `{"line":"web","session_id":"s","summary":"` + strings.Repeat("x", 3<<20) + `"}`, 413, nil},
		{"p1/lineage", `{"line":"web","session_id":"roll-2"}`, 502, nil},
	}
	for i, c := range cases {
		before := len(f.forwarded.Seen())
		code, out, _ := f.do("POST", c.path, c.body, c.headers...)
		var want []string
		if c.status == http.StatusBadGateway {
			want = []string{"POST /api/projects/" + c.path}
		}
		if code != c.status || !slices.Equal(f.forwarded.Seen()[before:], want) {
			t.Fatalf("case %d %s: code %d %v, want %d, unhandled %v", i, c.path, code, out, c.status, f.forwarded.Seen())
		}
	}
	if f.count() != 0 {
		t.Fatal("unhandled and refused requests wrote rows")
	}
}

func TestBrowserWriteWithOriginIsServedByGo(t *testing.T) {
	f := setup(t)
	code, out, _ := f.do("POST", "p1/lineage", `{"line":"web","session_id":"s"}`, "Origin", "http://127.0.0.1:7788")
	if code != 200 || len(f.forwarded.Seen()) != 0 {
		t.Fatal(code, out, f.forwarded.Seen())
	}
}

func TestCreateReadsRolloutTokensFromTheIdentityHome(t *testing.T) {
	f := setup(t)
	home := os.Getenv("HOME")
	cfg := "[[identities]]\nname = \"co9\"\nkind = \"codex\"\nenv = { CODEX_HOME = \"~/cx9\" }\n"
	if err := os.WriteFile(filepath.Join(f.dir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	day := filepath.Join(home, "cx9", "sessions", "2026", "11", "21")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"timestamp":"2026-11-21T10:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50000,"cached_input_tokens":40000,"output_tokens":1500},"last_token_usage":{"input_tokens":12000},"model_context_window":258400}}}` + "\n"
	filler := strings.Repeat(`{"type":"other"}`+"\n", 40000)
	if err := os.WriteFile(filepath.Join(day, "rollout-x-roll-1.jsonl"), []byte(line+filler+`{"type":"half"`), 0o600); err != nil {
		t.Fatal(err)
	}
	totals := &spyTotals{}
	lineage.SetSessionTotals(totals)
	t.Cleanup(func() { lineage.SetSessionTotals(nil) })
	out := f.ok("POST", "p1/lineage", `{"line":"web","session_id":"roll-1"}`)
	totals.expect(t, "roll-1", 50000)
	next := filepath.Join(home, ".codex", "sessions", "2026", "11", "21", "rollout-x-roll-3.jsonl")
	if err := os.MkdirAll(filepath.Dir(next), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(next, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	withheld := f.ok("POST", "p1/lineage/advance", `{"line":"web","session_id":"roll-3"}`)
	totals.expect(t, "roll-1", 50000)
	want(t, withheld, "session.tokens_withheld", "ownership_unproven", "session.input_tokens", nil)
	raw, err := sql.Open("sqlite", "file:"+db.Path(f.dir)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("INSERT INTO runs(id,bot_id,state,native_session_id,started_at) VALUES('r3','mgr','exited','roll-3','t')"); err != nil {
		t.Fatal(err)
	}
	proven := f.ok("POST", "p1/lineage/advance", `{"line":"web","session_id":"roll-3"}`)
	totals.expect(t, "roll-3", 50000)
	want(t, proven, "session.input_tokens", float64(50000))
	if _, has := proven["session"].(map[string]any)["tokens_withheld"]; has {
		t.Fatal("a proven session must not say its totals are withheld")
	}
	want(t, out, "session.input_tokens", float64(50000), "session.cached_input_tokens", float64(40000), "session.output_tokens", float64(1500), "session.context_tokens", float64(12000))
}

func TestWriteErrorsMapToRetryable503(t *testing.T) {
	f := setup(t)
	holder, err := sql.Open("sqlite", "file:"+db.Path(f.dir)+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	held, err := holder.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback() }()
	start := time.Now()
	code, out, header := f.do("POST", "p1/lineage", `{"line":"web","session_id":"s"}`)
	if code != 503 || header.Get("Retry-After") != "1" || out["reason"] != "db_busy" || time.Since(start) > 8*time.Second {
		t.Fatal(code, out, header, time.Since(start))
	}
	if e := apierr.FromWrite(db.ErrWriteTxBudget); e.Status != 503 || e.RetryAfter != "1" {
		t.Fatal(e)
	}
}

type spyTotals struct {
	session string
	total   promptcache.CodexTotalUsage
}

func (s *spyTotals) RecordSessionTotal(session string, total promptcache.CodexTotalUsage) {
	s.session, s.total = session, total
}

func (s *spyTotals) expect(t *testing.T, session string, input int64) {
	t.Helper()
	if s.session != session || s.total.Input != input {
		t.Fatal(s.session, s.total)
	}
}

func TestAnotherProjectsSessionGetsNoTotalsFromTheLocalRollout(t *testing.T) {
	f := setup(t)
	day := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "11", "21")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"timestamp":"2026-11-21T10:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50000,"cached_input_tokens":40000,"output_tokens":1500},"last_token_usage":{"input_tokens":12000},"model_context_window":258400}}}` + "\n"
	if err := os.WriteFile(filepath.Join(day, "rollout-x-roll-9.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	totals := &spyTotals{}
	lineage.SetSessionTotals(totals)
	t.Cleanup(func() { lineage.SetSessionTotals(nil) })
	out := f.ok("POST", "p1/lineage", `{"line":"web","session_id":"roll-9"}`)
	want(t, out, "session.tokens_withheld", "ownership_unproven", "session.input_tokens", nil, "session.cached_input_tokens", nil, "session.output_tokens", nil, "session.state", "active")
	if totals.session == "roll-9" {
		t.Fatal("another project's session had its totals read from the local rollout", totals.total)
	}
}
