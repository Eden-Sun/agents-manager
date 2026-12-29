package peers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const uiToken = "ui-token"

var noon = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

type world struct {
	t         *testing.T
	raw       *sql.DB
	handler   http.Handler
	resolver  auth.Resolver
	deps      Deps
	unhandled *depstest.Unhandled

	mu       sync.Mutex
	fence    *ports.HostFence
	fenceErr error
	stale    bool
	asked    []string
	agent    func(ctx context.Context, pane string) (*ports.HerdrAgentInfo, error)
	quotas   map[string]quota.Quota
	exempt   map[string]bool
}

type noKeepWarmWindows struct{}

func (noKeepWarmWindows) WindowOpen(string) bool { return false }
func (noKeepWarmWindows) EchoOpen(string) bool   { return false }
func (noKeepWarmWindows) RetainRuns([]string)    {}

func (w *world) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, "host "+host)
	return w.fence, w.fenceErr
}

func (w *world) IsCurrent(_ context.Context, f ports.HostFence) (bool, error) {
	return !w.stale && w.fence != nil && f == *w.fence, nil
}

func (w *world) AgentGet(ctx context.Context, _ ports.HostFence, session ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	w.mu.Lock()
	w.asked = append(w.asked, "agent "+session+" "+target)
	w.mu.Unlock()
	if w.agent == nil {
		return nil, errors.New("herdr is down")
	}
	return w.agent(ctx, target)
}

func (w *world) Get(key string) (quota.Quota, bool) { q, ok := w.quotas[key]; return q, ok }

func (w *world) IdentityForHost(_, name string) (quota.IdentityCfg, bool) {
	return quota.IdentityCfg{Name: name, Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/cfg/" + name}}, name == "cc1"
}
func (w *world) HostToolsDetected(string) bool { return true }
func (w *world) NoFiveHour(key string) bool    { return w.exempt[key] }
func (w *world) Now() time.Time                { return noon }

func (w *world) ChildAuthWired() bool { return true }
func (w *world) AuthenticateChild(_ context.Context, spawn, _ string) (string, string, int) {
	return spawn, "mgr", 0
}

func newWorld(t *testing.T) *world {
	t.Helper()
	store, path := testdb.ShadowStore(t, "")
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	w := &world{t: t, raw: raw, quotas: map[string]quota.Quota{}, exempt: map[string]bool{}}
	deputy := &relay.Deps{Store: store, Locks: relay.NewLocks()}
	w.deps = Deps{Store: store, Deputy: deputy, Agents: w, Hosts: w, Quotas: w, Identities: w, Clock: w,
		CacheClock: cacheclock.New(noKeepWarmWindows{}, portstest.NewFakeClock(noon.UnixMilli())),
		Clusters:   &expertcluster.Deps{Store: store, Quotas: w, Identities: w, FiveHour: w, Deputy: deputy}}
	if !Configure(w.deps) {
		t.Fatal("every part is there")
	}
	t.Cleanup(Reset)
	w.resolver = auth.Resolver{DB: raw, UIToken: auth.Fixed(uiToken), Child: w}
	w.unhandled = depstest.Live(t, deps.Deps{DB: raw, DataDir: filepath.Dir(path), UIToken: auth.Fixed(uiToken)})
	deps.SetChildAuthenticator(w)
	w.handler = routes.Handler(http.NotFoundHandler())
	w.exec("INSERT INTO projects(id,path,label,created_at,mode) VALUES('p1','/test/p1','p1','t','expert')")
	w.exec("INSERT INTO projects(id,path,label,created_at,mode) VALUES('p2','/test/p2','p2','t','expert')")
	return w
}

func (w *world) exec(stmt string, args ...any) {
	w.t.Helper()
	if _, err := w.raw.Exec(stmt, args...); err != nil {
		w.t.Fatalf("%s: %v", stmt, err)
	}
}

func (w *world) bot(id, role, set string) {
	w.t.Helper()
	w.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role) VALUES(?,'p1',?,'claude',?,'t',NULLIF(?,''))", id, "n-"+id, "tok-"+id, role)
	if set != "" {
		w.exec("UPDATE bots SET "+set+" WHERE id=?", id)
	}
}

func (w *world) run(id, status string) {
	w.t.Helper()
	w.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES(?,?,'running',?,'2026-09-02T00:00:00Z')", "run-"+id, id, status)
}

func (w *world) relay(id, from, to, state, track, at string) {
	w.t.Helper()
	w.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,track) VALUES(?,?,?,?,'p','[]',?,?,NULLIF(?,''))", id, from, to, id, state, at, track)
}

func (w *world) request(who, target string) (int, map[string]any) {
	w.t.Helper()
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/projects/"+target, nil)
	switch {
	case who == "user":
		r.Header.Set("X-AM-Token", uiToken)
	case strings.HasPrefix(who, "child:"):
		r.Header.Set("X-AM-Child-Spawn-Id", strings.TrimPrefix(who, "child:"))
		r.Header.Set("X-AM-Child-Token", "x")
	default:
		r.Header.Set("X-AM-Bot-Id", who)
		r.Header.Set("X-AM-Bot-Token", "tok-"+who)
	}
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (w *world) ok(who, target string) map[string]any {
	w.t.Helper()
	code, out := w.request(who, target)
	if code != http.StatusOK || len(w.unhandled.Seen()) != 0 {
		w.t.Fatalf("%s %s = %d %v (proxied %d)", who, target, code, out, len(w.unhandled.Seen()))
	}
	return out
}

func rowsOf(v map[string]any, key string) []map[string]any {
	list, _ := v[key].([]any)
	out := make([]map[string]any, len(list))
	for i, e := range list {
		out[i], _ = e.(map[string]any)
	}
	return out
}

func ids(list []map[string]any) string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = fmt.Sprint(e["id"])
	}
	return strings.Join(out, " ")
}

func (w *world) pick(v map[string]any, key, id string) map[string]any {
	w.t.Helper()
	for _, e := range rowsOf(v, key) {
		if e["id"] == id {
			return e
		}
	}
	w.t.Fatalf("%s is not among %s: %v", id, key, v)
	return nil
}

func reasons(c map[string]any) string {
	list, _ := c["reasons"].([]any)
	out := make([]string, len(list))
	for i, r := range list {
		out[i] = fmt.Sprint(r)
	}
	return strings.Join(out, "|")
}

func TestPeersAreTheOwnProjectsMembersIncludingStoppedOnes(t *testing.T) {
	w := newWorld(t)
	w.bot("spec", "specialist", "track='db', position=1")
	w.bot("mgr", "manager", "position=2")
	w.bot("stopped", "executor", "model='gpt-6-luna', position=3")
	w.bot("live", "executor", "position=4")
	w.bot("plain", "", "position=5")
	w.bot("kid", "executor", "parent_bot_id='mgr', managed_by='child', position=6")
	w.bot("cron", "scheduler", "")
	w.bot("gone", "executor", "deleted_at='t'")
	w.bot("far", "executor", "project_id='p2'")
	w.run("live", "idle")
	w.exec("UPDATE runs SET native_session_id='sid-live'")
	w.exec("INSERT INTO runs(id,bot_id,state,agent_status,native_session_id,started_at,ended_at) VALUES('old','stopped','stopped','idle','sid-old','t','t')")
	w.relay("a", "mgr", "live", "pending", "", "1")
	w.relay("b", "mgr", "live", "delivered", "", "2")
	w.relay("c", "mgr", "live", "answered", "", "3")

	out := w.ok("plain", "p1/peers")
	if got := ids(rowsOf(out, "peers")); got != "mgr stopped live plain kid spec" {
		t.Fatalf("own project only, specialists last, no scheduler: %s", got)
	}
	if out["project_id"] != "p1" || out["specialist_dispatch"] != true {
		t.Fatal(out)
	}
	for _, absent := range []string{"executor_pool", "acting_deputy", "candidates"} {
		if _, has := out[absent]; has {
			t.Errorf("%s does not belong in a plain list", absent)
		}
	}
	live := w.pick(out, "peers", "live")
	want := map[string]any{"id": "live", "name": "n-live", "kind": "claude", "role": "executor", "track": nil, "model": nil, "manager_use": true,
		"dispatchable": true, "host": "local", "run_state": "running", "agent_status": "unknown", "observed_at": nil, "status_stale": true,
		"open_requests": 2.0, "native_session_id": "sid-live", "tier": "standard"}
	if fmt.Sprint(live) != fmt.Sprint(want) {
		t.Errorf("live\n got %v\nwant %v", live, want)
	}
	stopped := w.pick(out, "peers", "stopped")
	if stopped["run_state"] != "stopped" || stopped["native_session_id"] != nil || stopped["tier"] != "cheap" || stopped["open_requests"] != 0.0 {
		t.Errorf("a stopped member is listed without a session: %v", stopped)
	}
	if _, has := w.pick(out, "peers", "mgr")["tier"]; has || w.pick(out, "peers", "spec")["track"] != "db" {
		t.Error("only executors carry a tier, and a specialist shows its track")
	}
	if got := ids(rowsOf(w.ok("user", "p1/peers"), "peers")); got != "mgr stopped live plain kid spec" {
		t.Errorf("the user sees the same list: %s", got)
	}
	if got := ids(rowsOf(w.ok("child:kid", "p1/peers"), "peers")); got != "mgr stopped live plain kid spec" {
		t.Errorf("a child sees its own project: %s", got)
	}
}

func TestAnotherProjectsPeersAreRefused(t *testing.T) {
	w := newWorld(t)
	w.bot("mgr", "manager", "")
	w.bot("kid", "", "parent_bot_id='mgr', managed_by='child'")
	w.bot("gone", "executor", "deleted_at='t'")
	w.exec("INSERT INTO projects(id,path,label,created_at,deleted_at) VALUES('closed','/test/c','c','t','t')")
	for _, who := range []string{"mgr", "child:kid"} {
		for _, target := range []string{"p2/peers", "p2/peers?for=db", "nowhere/peers"} {
			if code, out := w.request(who, target); code != http.StatusForbidden || out["peers"] != nil || out["candidates"] != nil {
				t.Errorf("%s %s = %d %v", who, target, code, out)
			}
		}
	}
	for _, target := range []string{"nowhere/peers", "closed/peers"} {
		code, out := w.request("user", target)
		if code != http.StatusNotFound || out["error"] != "not_found" || out["what"] != "project" {
			t.Errorf("%s = %d %v", target, code, out)
		}
	}

	as := func(h http.Header) context.Context {
		var got context.Context
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/projects/p1/peers", nil)
		r.Header = h
		auth.Middleware(w.resolver)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Context() })).ServeHTTP(httptest.NewRecorder(), r)
		if got == nil {
			t.Fatalf("%v was not let in", h)
		}
		return got
	}
	mgr := as(http.Header{"X-Am-Bot-Id": {"mgr"}, "X-Am-Bot-Token": {"tok-mgr"}})
	kid := as(http.Header{"X-Am-Child-Spawn-Id": {"kid"}, "X-Am-Child-Token": {"x"}})
	for name, ctx := range map[string]context.Context{"bot": mgr, "child": kid} {
		if _, e := w.deps.list(ctx, "p2", nil); e == nil || e.Status != http.StatusForbidden || e.Body["reason"] != "cross_project" {
			t.Errorf("%s past the outer gate is still refused: %+v", name, e)
		}
	}
	if _, e := w.deps.list(context.Background(), "p1", nil); e == nil || e.Status != http.StatusForbidden || e.Body["error"] != "forbidden" {
		t.Errorf("nobody in particular: %+v", e)
	}
	w.exec("UPDATE bots SET deleted_at='t' WHERE id='mgr'")
	if _, e := w.deps.list(mgr, "p1", nil); e == nil || e.Status != http.StatusForbidden || e.Body["reason"] != nil {
		t.Errorf("a bot deleted meanwhile: %+v", e)
	}
}

func TestASharedBotIsListedButNotDispatchable(t *testing.T) {
	w := newWorld(t)
	w.bot("caller", "", "")
	w.bot("shared", "", "")
	w.exec("INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES('shared','restricted','/w','t')")
	out := w.ok("caller", "p1/peers")
	p := w.pick(out, "peers", "shared")
	if p["dispatchable"] != false || p["dispatch_reason"] != "shared_bot_not_dispatchable" || p["shared"] != true {
		t.Error(p)
	}
	c := w.pick(out, "peers", "caller")
	if _, has := c["shared"]; has || c["dispatchable"] != true || c["dispatch_reason"] != nil || c["billing"] != nil {
		t.Error(c)
	}
}

func TestAnAPIAdvisorCanBeConsultedButAnAPIExecutorTakesNoWork(t *testing.T) {
	w := newWorld(t)
	w.bot("mgr", "manager", "")
	w.run("mgr", "idle")
	const why = "純 API 模型，不能接受 bot 派工"
	for _, kind := range []string{"claude-api", "openai-api"} {
		w.bot("adv-"+kind, "advisor", "kind='"+kind+"'")
		w.bot("exec-"+kind, "executor", "kind='"+kind+"'")
		w.run("exec-"+kind, "idle")
	}
	for _, kind := range []string{"claude-api", "openai-api"} {
		out := w.ok("mgr", "p1/peers")
		adv, exec := w.pick(out, "peers", "adv-"+kind), w.pick(out, "peers", "exec-"+kind)
		if _, has := adv["dispatch_reason"]; has || adv["dispatchable"] != true || adv["billing"] != "api" || adv["kind"] != kind {
			t.Errorf("advisor: %v", adv)
		}
		if exec["dispatchable"] != false || exec["billing"] != "api" || exec["dispatch_reason"] != why {
			t.Errorf("executor: %v", exec)
		}
		cand := w.pick(w.ok("mgr", "p1/peers?for=x"), "candidates", "exec-"+kind)
		if cand["eligible"] != false || !strings.HasPrefix(reasons(cand), why) {
			t.Errorf("candidate: %v", cand)
		}
	}
}

func TestInAParentChildProjectOnlyTopLevelBotsConsultTheAPIBot(t *testing.T) {
	w := newWorld(t)
	w.exec("UPDATE projects SET mode='parent_child'")
	w.bot("mgr", "", "")
	w.bot("kid", "", "parent_bot_id='mgr', managed_by='child'")
	w.bot("api", "", "kind='openai-api'")
	for who, want := range map[string]bool{"mgr": true, "kid": false, "child:kid": false, "user": false} {
		if p := w.pick(w.ok(who, "p1/peers"), "peers", "api"); p["dispatchable"] != want {
			t.Errorf("%s: %v", who, p)
		}
	}
}

func TestAMemberTheUserSwitchedOffIsShownButNotEligible(t *testing.T) {
	w := newWorld(t)
	w.bot("b1", "executor", "manager_use=0")
	w.run("b1", "idle")
	if p := w.pick(w.ok("b1", "p1/peers"), "peers", "b1"); p["manager_use"] != false || p["tier"] != "standard" {
		t.Error(p)
	}
	if c := w.pick(w.ok("b1", "p1/peers?for=track-1"), "candidates", "b1"); c["eligible"] != false || reasons(c) != "使用者已停用|額度未知|閒著" {
		t.Error(c)
	}
}

func TestCandidatesAreRankedByTrackThenIdlenessAndSayWhyNot(t *testing.T) {
	w := newWorld(t)
	w.bot("b1", "executor", "model='claude-haiku-5-5'")
	w.run("b1", "idle")
	w.bot("b2", "executor", "model='claude-sonnet-4-6'")
	w.run("b2", "blocked")
	w.bot("b3", "executor", "")
	w.bot("mgr", "manager", "")
	w.run("mgr", "idle")
	w.bot("far", "executor", "project_id='p2'")
	w.run("far", "idle")
	w.relay("rr1", "b1", "b1", "answered", "feature-x", "1")

	out := w.ok("b1", "p1/peers?for=feature-x")
	cands := rowsOf(out, "candidates")
	if ids(cands) != "b1 b2 b3" || out["project_id"] != "p1" || out["fork_suggestion"] != nil || out["peers"] != nil {
		t.Fatal(out)
	}
	want := map[string]any{"id": "b1", "name": "n-b1", "role": "executor", "model": "claude-haiku-5-5", "eligible": true, "score": 1100.0,
		"reasons": []any{"額度未知", "同 track", "閒著"}, "tier": "cheap"}
	if fmt.Sprint(cands[0]) != fmt.Sprint(want) {
		t.Errorf("\n got %v\nwant %v", cands[0], want)
	}
	if cands[1]["eligible"] != false || reasons(cands[1]) != "已阻塞|額度未知" || cands[2]["eligible"] != false || reasons(cands[2]) != "未執行|額度未知" {
		t.Errorf("%v\n%v", cands[1], cands[2])
	}

	w.exec("UPDATE runs SET state='starting' WHERE bot_id='b1'")
	if c := w.pick(w.ok("b1", "p1/peers?for=feature-x"), "candidates", "b1"); c["eligible"] != false || reasons(c) != "未執行|額度未知|同 track|閒著" {
		t.Errorf("a run still starting takes nothing: %v", c)
	}
	w.exec("UPDATE runs SET state='running'")

	w.relay("rr2", "b1", "b1", "pending", "feature-x", "2")
	after := w.ok("b1", "p1/peers?for=feature-x")
	if c := w.pick(after, "candidates", "b2"); c["eligible"] != false || !strings.Contains(reasons(c), "track 已由 n-b1 進行中") {
		t.Errorf("someone already holds the track: %v", c)
	}
	if c := w.pick(after, "candidates", "b1"); c["eligible"] != true || strings.Contains(reasons(c), "進行中") {
		t.Errorf("the holder itself goes on: %v", c)
	}

	w.relay("rr3", "mgr", "b1", "answered", "other", "3")
	if c := w.pick(w.ok("b1", "p1/peers?for=feature-x"), "candidates", "b1"); strings.Contains(reasons(c), "同 track") {
		t.Errorf("only the latest request counts for the track: %v", c)
	}
}

func TestEqualCandidatesGoCheapestModelFirstThenByID(t *testing.T) {
	w := newWorld(t)
	for _, c := range [][2]string{{"a", "gpt-9"}, {"b", "gpt-6-terra"}, {"c", "Claude-Sonnet-5"}, {"d", "claude-haiku-5-5"}, {"f", "claude-opus-5-5"}, {"e", "claude-opus-5-5"}} {
		w.bot(c[0], "executor", "model='"+c[1]+"'")
		w.run(c[0], "idle")
	}
	w.bot("0", "executor", "")
	w.run("0", "idle")
	w.bot("00", "executor", "model='claude-haiku-5-5'")
	if got := ids(rowsOf(w.ok("user", "p1/peers?for=x"), "candidates")); got != "d c b e f 0 a 00" {
		t.Fatal(got)
	}
}

func TestAWarmCacheOutranksACheaperModel(t *testing.T) {
	w := newWorld(t)
	turn := func(bot, completed string) {
		w.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,'t')", "cv-"+bot, bot)
		w.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,'web','completed','ok','2026-09-01T00:00:00Z',?)", "t-"+bot, "cv-"+bot, completed)
	}
	ago := func(d time.Duration) string { return noon.Add(-d).Format("2006-01-02T15:04:05.000Z") }
	for _, b := range []string{"edge", "cold", "warm", "cheap"} {
		w.bot(b, "executor", "model='claude-opus-5-5'")
		w.run(b, "idle")
	}
	w.exec("UPDATE bots SET model='claude-haiku-5-5' WHERE id='cheap'")
	w.bot("codex", "executor", "kind='codex'")
	w.run("codex", "idle")
	w.bot("codex-cold", "executor", "kind='codex'")
	w.run("codex-cold", "idle")
	w.bot("grok", "executor", "kind='grok'")
	w.run("grok", "idle")
	turn("edge", ago(60*time.Minute+59*time.Second))
	turn("cold", ago(61*time.Minute))
	turn("warm", ago(time.Minute))
	turn("grok", ago(time.Minute))
	turn("codex", ago(time.Minute))
	turn("codex-cold", ago(61*time.Minute))
	out := w.ok("user", "p1/peers?for=x")
	if got := ids(rowsOf(out, "candidates")); got != "warm codex cheap cold edge codex-cold grok" {
		t.Fatal(got)
	}
	for id, want := range map[string]float64{"edge": 100, "warm": 110, "codex": 110, "codex-cold": 100, "cold": 100, "cheap": 100, "grok": 100} {
		if c := w.pick(out, "candidates", id); c["score"] != want || strings.HasSuffix(reasons(c), "cache 熱") != (want == 110) {
			t.Errorf("%s: %v", id, c)
		}
	}
}

func TestCacheWarmRankingFollowsTheSharedClockVerdict(t *testing.T) {
	w := newWorld(t)
	at := func(hhmm string) string { return "2026-09-02T" + hhmm + ":00.000Z" }
	conv := func(bot, created string) {
		w.bot(bot, "executor", "model='claude-opus-5-5'")
		w.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", "cv-"+bot, bot, created)
	}
	turn := func(bot, id, created, completed, crid string) {
		w.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,created_at,completed_at) VALUES(?,?,'web','completed','ok',?, ?,?)", id, "cv-"+bot, crid, created, completed)
	}
	conv("kw20", at("10:00"))
	w.run("kw20", "idle")
	turn("kw20", "t-kw20", at("10:00"), at("10:30"), "")
	turn("kw20", "t-kw20-kw", at("11:38"), at("11:40"), "keep-warm:kw20")

	conv("old90", at("10:00"))
	w.run("old90", "idle")
	turn("old90", "t-old90", at("10:00"), at("10:30"), "")

	conv("kw90", at("09:50"))
	w.run("kw90", "idle")
	turn("kw90", "t-kw90", at("09:50"), at("10:10"), "")
	turn("kw90", "t-kw90-kw", at("10:28"), at("10:30"), "keep-warm:kw90")

	conv("halted", at("11:40"))
	turn("halted", "t-halted", at("11:40"), at("11:50"), "")

	out := w.ok("user", "p1/peers?for=x")
	want := map[string]float64{"kw20": 110, "old90": 100, "kw90": 100}
	for id, score := range want {
		c := w.pick(out, "candidates", id)
		if c["score"] != score || strings.HasSuffix(reasons(c), "cache 熱") != (score == 110) {
			t.Errorf("%s: %v", id, c)
		}
	}
	if c := w.pick(out, "candidates", "halted"); strings.Contains(reasons(c), "cache 熱") {
		t.Errorf("a bot with no run must not be warm: %v", c)
	}

	runs, err := db.AllActiveRuns(t.Context(), w.raw)
	if err != nil {
		t.Fatal(err)
	}
	byBot := map[string]db.Run{}
	for _, r := range runs {
		byBot[r.BotID] = r
	}
	lasts, err := cacheclock.LastTurnsByBot(t.Context(), w.raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"kw20", "old90", "kw90"} {
		r := byBot[id]
		var last *cacheclock.LastTurn
		if lt, ok := lasts[id]; ok {
			last = &lt
		}
		annotated := map[string]any{"id": r.ID, "agent_status": r.AgentStatus}
		if r.AgentStatusSince != nil {
			annotated["agent_status_since"] = *r.AgentStatusSince
		}
		w.deps.CacheClock.Annotate(annotated, "claude", last, noon)
		kid := kidscache.NewKid(id, &kidscache.RunView{ID: r.ID, AgentStatus: r.AgentStatus, StatusSince: r.AgentStatusSince}, annotated, last, noon)
		kidsWarm := kid.Status == "working" || (kid.WarmSecs != nil && *kid.WarmSecs > 0)
		rankingWarm := strings.HasSuffix(reasons(w.pick(out, "candidates", id)), "cache 熱")
		if kidsWarm != rankingWarm {
			t.Errorf("%s: kids warm %v (warm secs %v), ranking warm %v", id, kidsWarm, kid.WarmSecs, rankingWarm)
		}
	}
}

func TestASystemCompactedBotWithNoLaterCallIsNotWarm(t *testing.T) {
	w := newWorld(t)
	at := func(hhmm string) string { return "2026-09-02T" + hhmm + ":00.000Z" }
	turn := func(bot, id, created, completed, crid string) {
		w.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", "cv-"+bot, bot, created)
		w.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,created_at,completed_at) VALUES(?,?,'web','completed','ok',?, ?,?)", id, "cv-"+bot, crid, created, completed)
	}
	note := func(bot, id, when, content string) {
		w.exec("INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES(?,?,'system',?,'system',?)", id, "cv-"+bot, content, when)
	}
	idle := func(bot, kind string) {
		w.bot(bot, "executor", "model='claude-opus-5-5'")
		if kind != "" {
			w.exec("UPDATE bots SET kind=? WHERE id=?", kind, bot)
		}
		w.run(bot, "idle")
	}
	idle("auto", "")
	turn("auto", "t-auto", at("11:00"), at("11:50"), "")
	note("auto", "m-auto", at("11:55"), "Claude 閒置壓縮：200K tokens")

	idle("codexkeepwarm", "codex")
	turn("codexkeepwarm", "t-ckw", at("11:00"), at("11:50"), "")
	note("codexkeepwarm", "m-ckw", at("11:55"), "Codex 閒置壓縮：200K tokens")

	idle("laterturn", "")
	turn("laterturn", "t-later", at("11:00"), at("11:50"), "")
	note("laterturn", "m-later", at("11:40"), "Claude 閒置壓縮：200K tokens")

	idle("warmcall", "")
	turn("warmcall", "t-warm", at("11:00"), at("11:30"), "")
	note("warmcall", "m-warm-note", at("11:40"), "Claude 閒置壓縮：200K tokens")
	w.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,created_at,completed_at) VALUES('t-warm-kw',?,'web','completed','ok','keep-warm:test',?,?)", "cv-warmcall", at("11:48"), at("11:50"))

	idle("midturn", "")
	turn("midturn", "t-mid", at("11:00"), at("11:50"), "")
	note("midturn", "m-mid", at("11:30"), "Claude 閒置壓縮：200K tokens")

	idle("kwflight", "")
	turn("kwflight", "t-kwf", at("11:00"), at("11:30"), "")
	note("kwflight", "m-kwf", at("11:40"), "Claude 閒置壓縮：200K tokens")
	w.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,created_at,completed_at) VALUES('t-kwf-kw',?,'web','in_flight','ok','keep-warm:test2',?,NULL)", "cv-kwflight", at("11:45"))

	idle("manual", "")
	turn("manual", "t-manual", at("11:00"), at("11:50"), "")
	note("manual", "m-manual", at("11:55"), "手動 /compact：200K tokens")

	out := w.ok("user", "p1/peers?for=x")
	want := map[string]float64{"auto": 100, "codexkeepwarm": 100, "manual": 100, "laterturn": 110, "warmcall": 110, "midturn": 110, "kwflight": 110}
	for id, score := range want {
		c := w.pick(out, "candidates", id)
		if c["score"] != score || strings.HasSuffix(reasons(c), "cache 熱") != (score == 110) {
			t.Errorf("%s: %v", id, c)
		}
	}
}

func TestAnExhaustedFiveHourWindowOfTheRunsAccountRulesOut(t *testing.T) {
	w := newWorld(t)
	w.bot("e", "executor", "")
	w.run("e", "idle")
	see := func() string {
		c := w.pick(w.ok("user", "p1/peers?for=x"), "candidates", "e")
		return fmt.Sprint(c["eligible"], " ", reasons(c))
	}
	five := func(pct float64) quota.Quota { return quota.Quota{FiveHour: &quota.Window{UsedPct: pct}} }
	w.quotas["claude"] = quota.Quota{SevenDay: &quota.Window{UsedPct: 99}}
	if got := see(); got != "true 額度未知|閒著" {
		t.Error("no five-hour window:", got)
	}
	w.quotas["claude"] = five(84.9)
	if got := see(); got != "true 閒著" {
		t.Error("84.9:", got)
	}
	w.quotas["claude"] = five(85)
	if got := see(); got != "false 額度用盡|閒著" {
		t.Error("85:", got)
	}
	w.exec("UPDATE bots SET identity='cc1'")
	w.quotas["claude:cc1"] = five(1)
	if got := see(); got != "true 閒著" {
		t.Error("its own account has room:", got)
	}
	w.exec("UPDATE runs SET runtime_identity=''")
	if got := see(); got != "false 額度用盡|閒著" {
		t.Error("the running process is still on the default account:", got)
	}
	w.exec("UPDATE projects SET host='box'")
	if got := see(); got != "true 額度未知|閒著" {
		t.Error("another host is another quota:", got)
	}
	w.quotas["box/claude"] = five(90)
	if got := see(); got != "false 額度用盡|閒著" {
		t.Error("the host's own quota:", got)
	}
}

func TestANoFiveHourAccountIsPickedWithoutAFiveHourReading(t *testing.T) {
	w := newWorld(t)
	w.bot("e", "executor", "")
	w.run("e", "idle")
	w.exempt["claude"] = true
	see := func() string {
		c := w.pick(w.ok("user", "p1/peers?for=x"), "candidates", "e")
		return fmt.Sprint(c["eligible"], " ", reasons(c))
	}
	w.quotas["claude"] = quota.Quota{SevenDay: &quota.Window{UsedPct: 99}}
	if got := see(); got != "true 閒著" {
		t.Error("no five-hour window:", got)
	}
	w.quotas["claude"] = quota.Quota{FiveHour: &quota.Window{UsedPct: 100}, SevenDay: &quota.Window{UsedPct: 1}}
	if got := see(); got != "true 閒著" {
		t.Error("a leftover five-hour reading must not rule it out:", got)
	}
}

func TestATrackBusyInAnotherProjectDoesNotBlockThisOne(t *testing.T) {
	w := newWorld(t)
	w.bot("here", "executor", "")
	w.run("here", "idle")
	w.bot("there", "executor", "project_id='p2'")
	w.relay("rr-x", "there", "there", "pending", "billing", "1")
	if c := w.pick(w.ok("here", "p1/peers?for=billing"), "candidates", "here"); c["eligible"] != true || strings.Contains(reasons(c), "進行中") {
		t.Error(c)
	}
	w.bot("peer", "executor", "")
	w.relay("rr-y", "peer", "peer", "pending", "billing", "1")
	if c := w.pick(w.ok("here", "p1/peers?for=billing"), "candidates", "here"); c["eligible"] != false || !strings.Contains(reasons(c), "track 已由 n-peer 進行中") {
		t.Error(c)
	}
}

func TestTheTracksOwnSpecialistLeadsAndOtherSpecialistsDropOut(t *testing.T) {
	w := newWorld(t)
	w.bot("a-exec", "executor", "")
	w.run("a-exec", "idle")
	w.bot("mine", "specialist", "track='infra'")
	w.run("mine", "working")
	w.bot("other", "specialist", "track='ui'")
	w.run("other", "idle")
	w.bot("none", "specialist", "")
	cands := rowsOf(w.ok("user", "p1/peers?for=infra"), "candidates")
	if ids(cands) != "mine a-exec" || !strings.Contains(reasons(cands[0]), "專家（同 track）") {
		t.Fatal(cands)
	}
	if _, has := cands[0]["tier"]; has || cands[0]["score"] != 10.0 {
		t.Errorf("a specialist leads for its track, not its score: %v", cands[0])
	}
	w.exec("UPDATE runs SET state='stopped' WHERE bot_id='mine'")
	if got := ids(rowsOf(w.ok("user", "p1/peers?for=infra"), "candidates")); got != "a-exec mine" {
		t.Error("someone who can take the work comes first:", got)
	}
}

func TestABusyCodexOnTheTrackWithASessionIsTheForkSource(t *testing.T) {
	w := newWorld(t)
	w.bot("codex", "executor", "kind='codex'")
	w.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,ended_at) VALUES('old','codex','stopped','idle','t','t')")
	w.run("codex", "working")
	w.relay("rr", "codex", "codex", "delivered", "infra", "1")
	fork := func(track string) any { return w.ok("user", "p1/peers?for="+track)["fork_suggestion"] }
	if got := fork("infra"); got != nil {
		t.Error("no session, nothing to fork:", got)
	}
	w.exec("UPDATE runs SET native_session_id='sid-c' WHERE id='old'")
	want := fmt.Sprint(map[string]any{"source_bot_id": "codex", "name": "n-codex", "kind": "codex"})
	if got := fmt.Sprint(fork("infra")); got != want {
		t.Errorf("got %v want %v", got, want)
	}
	if got := fork("ui"); got != nil {
		t.Error("another track:", got)
	}
	w.exec("UPDATE runs SET agent_status='idle' WHERE id='run-codex'")
	if got := fork("infra"); got != nil {
		t.Error("an idle one is simply used:", got)
	}
	w.exec("UPDATE runs SET agent_status='unknown' WHERE id='run-codex'")
	if got := fork("infra"); got != nil {
		t.Error("unknown is not busy:", got)
	}
	w.exec("UPDATE runs SET agent_status='working' WHERE id='run-codex'")
	w.exec("UPDATE bots SET kind='claude'")
	if got := fork("infra"); got != nil {
		t.Error("only codex forks:", got)
	}
}

func team(w *world) {
	w.bot("mgr", "manager", "")
	w.bot("spec", "specialist", "track='db'")
	w.bot("e1", "executor", "")
	w.bot("e2", "executor", "")
	w.bot("e3", "executor", "")
	for _, b := range []string{"mgr", "spec", "e1", "e2", "e3"} {
		w.run(b, "idle")
	}
}

func TestASpecialistSeesWhomItMayDispatchDirectly(t *testing.T) {
	w := newWorld(t)
	team(w)
	const list, db = "p1/peers", "p1/peers?for=db"
	plain := w.ok("spec", list)
	for _, p := range rowsOf(plain, "peers") {
		want := any(nil)
		if p["role"] == "executor" {
			want = "direct"
		}
		if p["dispatch"] != want {
			t.Errorf("%v", p)
		}
	}
	cands := rowsOf(w.ok("spec", db), "candidates")
	if ids(cands) != "e1 e2 e3" {
		t.Fatal("a specialist is not its own candidate:", ids(cands))
	}
	for _, c := range cands {
		if c["eligible"] != true || c["dispatch"] != "direct" {
			t.Errorf("%v", c)
		}
	}

	for _, who := range []string{"mgr", "user", "e1"} {
		for _, p := range append(rowsOf(w.ok(who, list), "peers"), rowsOf(w.ok(who, db), "candidates")...) {
			if _, has := p["dispatch"]; has || strings.Contains(reasons(p), "需經管理者") {
				t.Errorf("%s does not get the specialist's view: %v", who, p)
			}
		}
	}

	w.exec("UPDATE bots SET parent_bot_id='mgr' WHERE id='e2'")
	if c := w.pick(w.ok("spec", db), "candidates", "e2"); c["eligible"] != false || c["dispatch"] != "via_manager" || !strings.Contains(reasons(c), "需經管理者") {
		t.Errorf("a child is the manager's: %v", c)
	}
	if p := w.pick(w.ok("spec", list), "peers", "e2"); p["dispatch"] != "via_manager" {
		t.Error(p)
	}
	w.exec("UPDATE bots SET parent_bot_id=NULL WHERE id='e2'")

	w.bot("spec2", "specialist", "track='db'")
	w.run("spec2", "idle")
	if c := w.pick(w.ok("spec", db), "candidates", "spec2"); c["eligible"] != false || !strings.Contains(reasons(c), "需經管理者") || c["dispatch"] != nil {
		t.Errorf("a fellow specialist goes through the manager: %v", c)
	}

	w.exec("UPDATE projects SET specialist_dispatch=0")
	plain = w.ok("spec", list)
	if plain["specialist_dispatch"] != false {
		t.Error(plain["specialist_dispatch"])
	}
	for _, p := range rowsOf(plain, "peers") {
		if p["role"] == "executor" && p["dispatch"] != "via_manager" {
			t.Errorf("switched off: %v", p)
		}
	}
	if c := w.pick(w.ok("spec", db), "candidates", "e1"); c["eligible"] != false || c["dispatch"] != "via_manager" || !strings.Contains(reasons(c), "需經管理者") {
		t.Errorf("switched off: %v", c)
	}

	w.exec("UPDATE projects SET mode='parent_child'")
	if p := w.pick(w.ok("spec", list), "peers", "e1"); p["dispatch"] != nil {
		t.Errorf("roles mean nothing outside an expert project: %v", p)
	}
}

func TestASpecialistsOwnTrackWorkDoesNotBlockItButSomeoneElsesDoes(t *testing.T) {
	w := newWorld(t)
	team(w)
	const db = "p1/peers?for=db"
	see := func(who, id string) string {
		c := w.pick(w.ok(who, db), "candidates", id)
		return fmt.Sprint(c["eligible"], " ", reasons(c))
	}
	w.relay("cp-1", "mgr", "spec", "delivered", "db", "1")
	for _, e := range []string{"e1", "e2", "e3"} {
		if got := see("spec", e); got != "true 額度未知|閒著" {
			t.Errorf("the track is its own to hand out: %s %s", e, got)
		}
	}
	if got := see("mgr", "e1"); got != "false 額度未知|track 已由 n-spec 進行中|閒著" {
		t.Error("to the manager the specialist holds it:", got)
	}
	w.relay("cp-2", "spec", "e1", "delivered", "db", "2")
	if got := see("spec", "e2"); got != "true 額度未知|閒著" {
		t.Error("its own pieces do not clash:", got)
	}
	if got := see("spec", "e1"); got != "true 額度未知|同 track|閒著" {
		t.Error(got)
	}
	w.relay("cp-3", "mgr", "e3", "delivered", "db", "3")
	for _, e := range []string{"e1", "e2"} {
		if got := see("spec", e); !strings.HasPrefix(got, "false ") || !strings.Contains(got, "track 已由 n-e3 進行中") {
			t.Errorf("someone else's work still blocks: %s %s", e, got)
		}
	}
	w.relay("cp-4", "mgr", "e2", "pending", "db", "4")
	if got := see("spec", "e1"); !strings.Contains(got, "track 已由 n-e2 進行中") {
		t.Error("the latest one is named:", got)
	}
}

func TestAnActingDeputyGetsTheManagersView(t *testing.T) {
	w := newWorld(t)
	team(w)
	w.exec("UPDATE projects SET specialist_dispatch=0 WHERE id='p1'")
	const list, db = "p1/peers", "p1/peers?for=db"
	out := w.ok("spec", db)
	if _, has := out["acting_deputy"]; has || !strings.Contains(reasons(w.pick(out, "candidates", "e1")), "需經管理者") {
		t.Fatal(out)
	}
	w.exec("UPDATE projects SET deputy_bot_id='spec', deputy_after_sec=60 WHERE id='p1'")
	if _, has := w.ok("spec", list)["acting_deputy"]; has {
		t.Error("being named deputy is not yet standing in")
	}
	w.relay("ad-r", "e1", "spec", "delivered", "", "1")
	w.exec("UPDATE relay_requests SET redirected_from='mgr', redirected_at='t'")
	out = w.ok("spec", db)
	if c := w.pick(out, "candidates", "e1"); out["acting_deputy"] != true || c["eligible"] != true || c["dispatch"] != nil || reasons(c) != "額度未知|閒著" {
		t.Fatal(out)
	}
	if got := ids(rowsOf(out, "candidates")); got != "e1 e2 e3" {
		t.Error("still not its own candidate:", got)
	}
	out = w.ok("spec", list)
	if out["acting_deputy"] != true {
		t.Error(out)
	}
	for _, p := range rowsOf(out, "peers") {
		if _, has := p["dispatch"]; has {
			t.Errorf("%v", p)
		}
	}
	w.exec("UPDATE bots SET parent_bot_id='mgr' WHERE id='spec'")
	if _, has := w.ok("spec", list)["acting_deputy"]; has {
		t.Error("a child never stands in")
	}
}

func TestTheScreenStatusCountsOnlyFromTheRightPaneOnTheSameConnection(t *testing.T) {
	w := newWorld(t)
	w.exec("UPDATE projects SET host='box'")
	w.bot("e", "executor", "")
	w.run("e", "idle")
	w.exec("UPDATE runs SET herdr_session='main', pane_id='w1:p1'")
	w.fence = &ports.HostFence{HostID: "box", Generation: 3}
	w.agent = func(_ context.Context, pane string) (*ports.HerdrAgentInfo, error) {
		return &ports.HerdrAgentInfo{PaneID: pane, Status: "blocked"}, nil
	}
	see := func() string {
		p := w.pick(w.ok("user", "p1/peers"), "peers", "e")
		c := w.pick(w.ok("user", "p1/peers?for=x"), "candidates", "e")
		return fmt.Sprint(p["agent_status"], " ", p["observed_at"] != nil, " ", c["eligible"])
	}
	const live, asStored = "blocked true false", "unknown false true"
	if got := see(); got != live {
		t.Fatal(got)
	}
	if !slices.Contains(w.asked, "host box") || !slices.Contains(w.asked, "agent main w1:p1") {
		t.Error(w.asked)
	}
	blocked := w.agent
	w.agent = func(_ context.Context, pane string) (*ports.HerdrAgentInfo, error) {
		return &ports.HerdrAgentInfo{PaneID: pane, Status: "done"}, nil
	}
	w.exec("UPDATE runs SET agent_status='working'")
	if c := w.pick(w.ok("user", "p1/peers?for=x"), "candidates", "e"); c["score"] != 100.0 || reasons(c) != "額度未知|閒著" {
		t.Error("one that just finished is free:", c)
	}
	w.exec("UPDATE runs SET agent_status='idle'")
	w.agent = blocked
	w.stale = true
	if got := see(); got != asStored {
		t.Error("the connection was replaced meanwhile:", got)
	}
	w.stale = false
	w.fenceErr = errors.New("no such host")
	if got := see(); got != asStored {
		t.Error("the host is unknown:", got)
	}
	w.fenceErr = nil
	fence := w.fence
	w.fence = nil
	if got := see(); got != asStored {
		t.Error("the host is offline:", got)
	}
	w.fence = fence
	answer := w.agent
	w.agent = func(context.Context, string) (*ports.HerdrAgentInfo, error) {
		return &ports.HerdrAgentInfo{PaneID: "w1:p2", Status: "blocked"}, nil
	}
	if got := see(); got != asStored {
		t.Error("another pane answered:", got)
	}
	w.agent = func(context.Context, string) (*ports.HerdrAgentInfo, error) { return nil, nil }
	if got := see(); got != asStored {
		t.Error("the pane is gone:", got)
	}
	w.agent = nil
	if got := see(); got != asStored {
		t.Error("herdr failed:", got)
	}
	w.agent = answer
	for _, col := range []string{"herdr_session", "pane_id"} {
		w.exec("UPDATE runs SET herdr_session='main', pane_id='w1:p1'")
		w.exec("UPDATE runs SET " + col + "=NULL")
		w.asked = nil
		if got := see(); got != asStored || len(w.asked) != 0 {
			t.Errorf("without %s there is nothing to ask: %s %v", col, got, w.asked)
		}
	}
}

func TestAHungPaneIsGivenTwoSeconds(t *testing.T) {
	w := newWorld(t)
	w.bot("e", "executor", "")
	w.run("e", "idle")
	w.exec("UPDATE runs SET herdr_session='main', pane_id='w1:p1'")
	w.fence = &ports.HostFence{HostID: "local", Generation: 1}
	release := make(chan struct{})
	defer close(release)
	left := make(chan time.Duration, 1)
	w.agent = func(ctx context.Context, _ string) (*ports.HerdrAgentInfo, error) {
		at, _ := ctx.Deadline()
		left <- time.Until(at)
		<-release
		return nil, nil
	}
	if p := w.pick(w.ok("user", "p1/peers"), "peers", "e"); p["agent_status"] != "unknown" || p["run_state"] != "running" {
		t.Error(p)
	}
	if got := <-left; got <= time.Second || got > 2*time.Second {
		t.Error(got)
	}
}

func TestQueriesAreReadLikeAxumInsteadOfLeftToTheUpstream(t *testing.T) {
	w := newWorld(t)
	w.bot("mgr", "manager", "")
	for target, status := range map[string]int{"p1/peers?for=a&for=b": http.StatusBadRequest, "p1/peers?for=%FF": http.StatusOK, "p1/peers?for=%zz": http.StatusOK, "%FF/peers": http.StatusBadRequest} {
		before := len(w.unhandled.Seen())
		if code, _ := w.request("user", target); code != status || len(w.unhandled.Seen()) != before {
			t.Errorf("%s = %d, proxied %d, want %d", target, code, len(w.unhandled.Seen())-before, status)
		}
	}
	if out := w.ok("user", "p1/peers?for="); out["candidates"] == nil {
		t.Error("an empty track is still a track:", out)
	}
	if out := w.ok("user", "p1/peers?other=1"); out["peers"] == nil {
		t.Error(out)
	}
	Reset()
	if code, out := w.request("user", "p1/peers"); code != http.StatusBadGateway || out["error"] != "not_handled_in_go" || !slices.Equal(w.unhandled.Seen(), []string{"GET /api/projects/p1/peers"}) {
		t.Error("not configured:", code, out, w.unhandled.Seen())
	}
}

func TestEveryPartIsNeededBeforeGoAnswers(t *testing.T) {
	w := newWorld(t)
	clusters := *w.deps.Clusters.(*expertcluster.Deps)
	clusters.FiveHour = nil
	for name, drop := range map[string]func(*Deps){
		"store": func(d *Deps) { d.Store = nil }, "clusters": func(d *Deps) { d.Clusters = nil }, "deputy": func(d *Deps) { d.Deputy = nil },
		"agents": func(d *Deps) { d.Agents = nil }, "hosts": func(d *Deps) { d.Hosts = nil }, "quotas": func(d *Deps) { d.Quotas = nil },
		"identities": func(d *Deps) { d.Identities = nil }, "clock": func(d *Deps) { d.Clock = nil },
		"clusters' five-hour rule": func(d *Deps) { d.Clusters = &clusters },
		"deputy's store":           func(d *Deps) { d.Deputy = &relay.Deps{Locks: relay.NewLocks()} },
	} {
		Configure(w.deps)
		d := w.deps
		drop(&d)
		if Configure(d) || current.Load() != nil {
			t.Errorf("without %s the group must stay closed", name)
		}
	}
}

func TestListNamesTheClustersOfTheProject(t *testing.T) {
	w := newWorld(t)
	team(w)
	out := w.ok("user", "p1/peers")
	clusters := rowsOf(out, "clusters")
	if len(clusters) != 1 || fmt.Sprint(clusters[0]["members"]) != "[e1 e2 e3]" || clusters[0]["idle"] != 3.0 {
		t.Fatal(out["clusters"])
	}
	w.exec("UPDATE bots SET project_id='p2' WHERE id IN ('e2','e3')")
	if got := fmt.Sprint(w.ok("user", "p1/peers")["clusters"]); got != "[]" {
		t.Error("one left is no cluster:", got)
	}
}
