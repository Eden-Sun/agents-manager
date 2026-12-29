package expertcluster

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func memberByID(ms []Member, id string) *Member {
	for i := range ms {
		if ms[i].ID == id {
			return &ms[i]
		}
	}
	return nil
}

func filterTier(ms []Member, tier string) []Member {
	var out []Member
	for _, m := range ms {
		if TierOf(m.Kind, m.Model) == tier {
			out = append(out, m)
		}
	}
	return out
}

func TestProjectExecutorsReadsMenuOrderFromConfigAndAutoPicksTop(t *testing.T) {
	e := newEnv(t)
	manager := e.expertMember("mgr-menu", "manager", "idle")
	a := e.expertMember("menu-a", "executor", "idle")
	b := e.expertMember("menu-b", "executor", "idle")
	e.exec("UPDATE runs SET status_json=?, agent_status_since=? WHERE bot_id=?", `{"context_window":{"used_percentage":70}}`, "2026-11-02T01:00:00Z", b)
	e.exec("UPDATE runs SET status_json=?, agent_status_since=? WHERE bot_id=?", `{"context_window":{"used_percentage":5}}`, "2026-11-02T05:00:00Z", a)
	e.menu[e.pid] = map[string]int{b: 0, a: 1}
	ms := e.executors()
	if p := memberByID(ms, b).MenuPos; p == nil || *p != 0 {
		t.Fatal(p)
	}
	if p := memberByID(ms, a).MenuPos; p == nil || *p != 1 {
		t.Fatal(p)
	}
	if memberByID(ms, manager) != nil {
		t.Fatal("管理者不是執行者")
	}
	if got := idOf(PickBestMember(filterTier(ms, "cheap"), nil)); got != b {
		t.Fatal("menu 上面的 b 勝過 context 較低、cache 較熱的 a")
	}
}

func TestAMemberWithAQueuedTurnIsNotPickedAsIdle(t *testing.T) {
	e := newEnv(t)
	e.expert()
	e.expertMember("mgr-q", "manager", "idle")
	a := e.expertMember("q-a", "executor", "idle")
	b := e.expertMember("q-b", "executor", "idle")
	first := idOf(e.cluster("haiku").PickBest(nil))
	taken, other := a, b
	if first != a {
		taken, other = b, a
	}
	var runID string
	e.row("SELECT id FROM runs WHERE bot_id=?", []any{taken}, &runID)
	conv := db.NewULID()
	e.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", conv, taken, db.Now())
	for _, status := range []string{"queued", "in_flight"} {
		e.exec("DELETE FROM turns WHERE conversation_id=?", conv)
		e.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'web',?,'pending',?)", db.NewULID(), conv, runID, status, db.Now())
		if e.deps.MemberIdle(e.ctx, taken) {
			t.Fatalf("%s: a member that was just handed work is not idle", status)
		}
		if got := idOf(e.cluster("haiku").PickBest(nil)); got != other {
			t.Fatalf("%s: the next request goes to the other idle member", status)
		}
	}
	e.exec("UPDATE turns SET status='completed' WHERE conversation_id=?", conv)
	if !e.deps.MemberIdle(e.ctx, taken) {
		t.Fatal("finished turns do not keep a member busy")
	}
}

func TestResolvePicksIdleMemberSkipsDisabledAndRefusesNonManager(t *testing.T) {
	e := newEnv(t)
	e.expert()
	manager := e.expertMember("mgr", "manager", "idle")
	busy := e.expertMember("w1", "executor", "working")
	off := e.expertMember("w2", "executor", "idle")
	idle := e.expertMember("w3", "executor", "idle")
	e.exec("UPDATE bots SET manager_use=0 WHERE id=?", off)
	cs := e.clusters()
	if len(cs) != 1 || cs[0].Name != "haiku" || len(cs[0].Members) != 3 {
		t.Fatal(ids(cs))
	}
	if s, err := e.deps.SenderScope(e.ctx, e.bot(manager)); err != nil || s == nil || !s.IsAll() {
		t.Fatal(s, err)
	}
	if got := idOf(cs[0].PickBest(nil)); got != idle {
		t.Fatal(got)
	}
	if s, err := e.deps.SenderScope(e.ctx, e.bot(busy)); err != nil || s != nil {
		t.Fatal("executor may not dispatch to a cluster", s, err)
	}
	if e.cluster("nope") != nil {
		t.Fatal("unknown cluster")
	}
}

func TestANamedClusterWithOnlyQuotaBlockedMembersDoesNotRouteToOne(t *testing.T) {
	e := newEnv(t)
	e.expert()
	e.expertMember("mgr-quota-cluster", "manager", "idle")
	a := e.expertMember("quota-cluster-a", "executor", "idle")
	b := e.expertMember("quota-cluster-b", "executor", "working")
	e.quotas.set(qm.QuotaKey("local", "claude"), critical())
	c := e.cluster("haiku")
	if c.PickBest(nil) != nil || c.PickToStart() != nil {
		t.Fatal("no dispatchable member")
	}
	for _, m := range c.Members {
		if m.ManagerUse && !m.QuotaBlocked {
			t.Fatal("resolve fallback would pick a blocked member")
		}
	}
	for _, m := range e.executors() {
		if (m.ID == a || m.ID == b) && !m.QuotaBlocked {
			t.Fatal(m.ID)
		}
	}
}

func TestNoFiveHourKeyIgnoresAnExhaustedFiveHourWindow(t *testing.T) {
	e := newEnv(t)
	a := e.expertMember("ultra-a", "executor", "idle")
	key := qm.QuotaKey("local", "claude")
	e.quotas.set(key, critical())
	if !memberByID(e.executors(), a).QuotaBlocked {
		t.Fatal("5h critical blocks")
	}
	e.deps.FiveHour = fiveHourSet{key: true}
	if memberByID(e.executors(), a).QuotaBlocked {
		t.Fatal("Ultra／no_five_hour 的 key 不看 5h")
	}
	q := critical()
	q.FiveHour, q.SevenDay = nil, q.FiveHour
	e.quotas.set(key, q)
	if !memberByID(e.executors(), a).QuotaBlocked {
		t.Fatal("7d critical still blocks")
	}
}

func TestAutoResolveScoresSingletonExecutorsByTrackAndContext(t *testing.T) {
	e := newEnv(t)
	manager := e.expertMember("mgr-auto", "manager", "idle")
	dbw := e.expertMember("db-worker", "executor", "idle")
	infra := e.expertMember("infra-worker", "executor", "idle")
	e.exec("UPDATE bots SET identity='db-quota-test' WHERE id=?", dbw)
	e.exec("UPDATE bots SET track='db' WHERE id=?", dbw)
	e.exec("UPDATE bots SET model='gpt-6-luna', track='infra' WHERE id=?", infra)
	e.exec("UPDATE runs SET status_json=? WHERE bot_id=?", `{"context_window":{"used_percentage":82}}`, dbw)
	e.exec("UPDATE runs SET status_json=? WHERE bot_id=?", `{"context_window":{"used_percentage":8}}`, infra)
	scope, err := e.deps.SenderScope(e.ctx, e.bot(manager))
	if err != nil || scope == nil {
		t.Fatal(scope, err)
	}
	cheap := filterTier(e.executors(), "cheap")
	if idOf(PickBestMember(cheap, sp("db"))) != dbw {
		t.Fatal("matching track wins before context")
	}
	if idOf(PickBestMember(cheap, nil)) != infra {
		t.Fatal("singleton workers participate; lower context wins")
	}
	if cq := critical(); !cq.Exhausted(qm.FiveHour, time.Now().UTC()) {
		t.Fatal("fixture must be critical")
	}
	key := qm.QuotaKey("local", qm.QuotaBaseForHost(noIdentities{}, "local", "claude", sp("db-quota-test")))
	e.quotas.set(key, critical())
	ms := e.executors()
	if !memberByID(ms, dbw).QuotaBlocked {
		t.Fatalf("quota key %s", key)
	}
	if memberByID(ms, infra).QuotaBlocked {
		t.Fatal("infra")
	}
	if idOf(PickBestMember(filterTier(ms, "cheap"), sp("db"))) != infra {
		t.Fatal("critical identity quota blocks the otherwise matching-track worker")
	}
	e.exec("UPDATE bots SET identity='db-quota-test' WHERE id=?", infra)
	cheap = filterTier(e.executors(), "cheap")
	if PickBestMember(cheap, sp("db")) != nil || PickToStartMember(cheap) != nil {
		t.Fatal("when every candidate is blocked, do not route to one as a pending placeholder")
	}
}

func TestPendingNamedClusterStaysOnOriginalKeyWhenTargetChangesOrIsDeleted(t *testing.T) {
	for _, change := range []string{"model", "effort", "identity", "deleted"} {
		e := newEnv(t)
		e.expert()
		manager := e.expertMember("mgr", "manager", "idle")
		a := e.expertMember("original", "executor", "working")
		b := e.expertMember("original-peer", "executor", "idle")
		c := e.expertMember("other", "executor", "idle")
		e.exec("UPDATE bots SET model='claude-sonnet-5-5' WHERE id=?", c)
		e.insertRequest("r", manager, a, "key", "haiku")
		e.insertRequest("r2", manager, a, "key2", "haiku")
		stmt := map[string]string{"model": "UPDATE bots SET model='claude-sonnet-5-5' WHERE id=?", "effort": "UPDATE bots SET effort='high' WHERE id=?",
			"identity": "UPDATE bots SET identity='other' WHERE id=?", "deleted": "UPDATE bots SET deleted_at='2026-01-01T00:00:00Z' WHERE id=?"}[change]
		e.exec(stmt, a)
		e.status(a, "idle")
		if got := e.claim("r", a, "haiku"); got == nil || *got != b {
			t.Fatal(change, got)
		}
		var to, raw string
		e.row("SELECT to_bot_id,cluster_key FROM relay_requests WHERE id='r'", nil, &to, &raw)
		if k, ok := ParseClusterKey(raw); to != b || !ok || k.Model != "claude-haiku-5-5" {
			t.Fatal(change, to, raw)
		}
		e.exec("UPDATE bots SET deleted_at='2026-01-01T00:00:00Z' WHERE id=?", b)
		if got := e.claim("r2", a, "haiku"); got != nil {
			t.Fatal(change, *got)
		}
		state, to, _ := e.state("r2")
		if state != "failed" || to == c {
			t.Fatal(change, state, to)
		}
	}
}

func TestLegacyNamedRequestWithoutAKeyFailsClosed(t *testing.T) {
	e := newEnv(t)
	manager := e.expertMember("mgr", "manager", "idle")
	a := e.expertMember("w1", "executor", "idle")
	e.insertRequest("r", manager, a, "key", "haiku")
	e.exec("UPDATE relay_requests SET cluster_key=NULL WHERE id='r'")
	if got := e.claim("r", a, "haiku"); got != nil {
		t.Fatal(*got)
	}
	if state, _, errText := e.state("r"); state != "failed" || errText == nil || !strings.Contains(*errText, "original cluster identity unavailable") {
		t.Fatal(state, errText)
	}
}

func TestQueuedRequestGoesToTheFirstMemberThatTurnsIdle(t *testing.T) {
	e := newEnv(t)
	e.expert()
	manager := e.expertMember("mgr", "manager", "idle")
	a := e.expertMember("w1", "executor", "working")
	b := e.expertMember("w2", "executor", "working")
	e.insertRequest("rq", manager, a, "k", "haiku")
	if got := e.claim("rq", a, "haiku"); got != nil {
		t.Fatal(*got)
	}
	e.status(b, "idle")
	if got := e.claim("rq", a, "haiku"); got == nil || *got != b {
		t.Fatal(got)
	}
	if _, to, _ := e.state("rq"); to != b {
		t.Fatal(to)
	}
}

func TestAutoPendingRequestReselectsAcrossExecutorsAndFailsWithoutATierCandidate(t *testing.T) {
	e := newEnv(t)
	manager := e.expertMember("mgr-auto-claim", "manager", "idle")
	a := e.expertMember("w-auto-a", "executor", "working")
	b := e.expertMember("w-auto-b", "executor", "idle")
	e.exec("UPDATE bots SET model='gpt-6-luna' WHERE id=?", b)
	e.insertRequest("rq-auto", manager, a, "k-auto", "auto:cheap")
	if got := e.claim("rq-auto", a, "auto:cheap"); got == nil || *got != b {
		t.Fatal(got)
	}
	if _, to, _ := e.state("rq-auto"); to != b {
		t.Fatal(to)
	}
	e.insertRequest("rq-auto-gone", manager, a, "k-auto-gone", "auto:strong")
	if got := e.claim("rq-auto-gone", a, "auto:strong"); got != nil {
		t.Fatal(*got)
	}
	if state, _, _ := e.state("rq-auto-gone"); state != "failed" {
		t.Fatal("tier without any live executor fails instead of waiting forever")
	}
}

func TestPendingClusterRequestSurvivesRenameAndFailsWhenClusterVanishes(t *testing.T) {
	e := newEnv(t)
	e.expert()
	manager := e.expertMember("mgr", "manager", "idle")
	a := e.expertMember("w1", "executor", "working")
	b := e.expertMember("w2", "executor", "working")
	e.exec("UPDATE bots SET effort='low' WHERE id IN (?,?)", a, b)
	if !reflect.DeepEqual(ids(e.clusters()), []string{"haiku"}) {
		t.Fatal(ids(e.clusters()))
	}
	e.insertRequest("rq", manager, a, "k", "haiku")
	for _, n := range []string{"h1", "h2"} {
		h := e.expertMember(n, "executor", "idle")
		e.exec("UPDATE bots SET effort='high' WHERE id=?", h)
	}
	if !reflect.DeepEqual(ids(e.clusters()), []string{"haiku-high", "haiku-low"}) {
		t.Fatal(ids(e.clusters()))
	}
	if got := e.claim("rq", a, "haiku"); got != nil {
		t.Fatal("原群集全忙：繼續等，不能被 high 群集接走")
	}
	e.status(b, "idle")
	if got := e.claim("rq", a, "haiku"); got == nil || *got != b {
		t.Fatal(got)
	}
	e.insertRequest("rq2", manager, a, "k2", "haiku")
	e.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), b)
	if got := e.claim("rq2", a, "haiku"); got != nil {
		t.Fatal(*got)
	}
	if state, _, errText := e.state("rq2"); state != "pending" || errText != nil {
		t.Fatal(state, errText)
	}
	e.status(a, "idle")
	if got := e.claim("rq2", a, "haiku"); got == nil || *got != a {
		t.Fatal(got)
	}
}

func TestAllStoppedClusterDispatchStartsExactlyOneMember(t *testing.T) {
	e := newEnv(t)
	e.expert()
	manager := e.expertMember("mgr", "manager", "idle")
	var botIDs []string
	for _, n := range []string{"w1", "w2"} {
		id := e.claudeBot(n)
		e.exec("UPDATE bots SET role='executor', model='claude-haiku-5-5' WHERE id=?", id)
		botIDs = append(botIDs, id)
	}
	cs := e.clusters()
	if len(cs) != 1 || len(cs[0].Members) != 2 {
		t.Fatal(ids(cs))
	}
	started, done := e.deps.startOne(e.ctx, e.pid, "haiku")
	if started == nil {
		t.Fatal("nothing started")
	}
	<-done
	first := *started
	if e.starter.n() != 1 || e.starter.calls[0] != first {
		t.Fatal(e.starter.calls)
	}
	run := e.fakeRun(first)
	e.exec("UPDATE runs SET state='starting' WHERE id=?", run)
	if got := e.deps.StartOneIfNeeded(e.ctx, e.pid, "haiku"); got != nil {
		t.Fatal("已有啟動中的就不再啟動", *got)
	}
	e.exec("UPDATE runs SET state='running', agent_status='idle' WHERE bot_id=?", first)
	other := botIDs[0]
	if other == first {
		other = botIDs[1]
	}
	e.insertRequest("rq", manager, other, "k", "haiku")
	if got := e.claim("rq", other, "haiku"); got == nil || *got != first {
		t.Fatal(got)
	}
}

type specFx struct {
	*env
	mgr, spec, e1, e2 string
}

func newSpecFx(t *testing.T) specFx {
	e := newEnv(t)
	e.expert()
	var out []string
	for _, r := range []struct {
		name, role string
		track      *string
	}{{"gc-mgr", "manager", nil}, {"gc-spec", "specialist", sp("db")}, {"gc-e1", "executor", nil}, {"gc-e2", "executor", nil}} {
		id := e.claudeBot(r.name)
		e.exec("UPDATE bots SET role=?, track=?, model='claude-haiku-5-5' WHERE id=?", r.role, r.track, id)
		run := e.fakeRun(id)
		e.exec("UPDATE runs SET state='running', agent_status='working', runtime_role_policy=? WHERE id=?", e.pid+":local:expert:"+r.role, run)
		out = append(out, id)
	}
	return specFx{env: e, mgr: out[0], spec: out[1], e1: out[2], e2: out[3]}
}

func (f specFx) scope(id string) *Scope {
	f.t.Helper()
	s, err := f.deps.SenderScope(f.ctx, f.bot(id))
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f specFx) switchDispatch(on bool) {
	f.exec("UPDATE projects SET specialist_dispatch=? WHERE id=?", on, f.pid)
}

func TestASpecialistResolvesAClusterWhileTheSwitchIsOn(t *testing.T) {
	f := newSpecFx(t)
	f.status(f.e2, "idle")
	s := f.scope(f.spec)
	if s == nil || s.IsAll() || !reflect.DeepEqual(s.IDs(), map[string]struct{}{f.e1: {}, f.e2: {}}) {
		t.Fatal(s)
	}
	c := f.cluster("haiku").Restricted(*s)
	if got := idOf(c.PickBest(nil)); got != f.e2 {
		t.Fatal(got)
	}
	if got := idOf(f.cluster("haiku").Restricted(*f.scope(f.mgr)).PickBest(nil)); got != f.e2 {
		t.Fatal(got)
	}
	f.exec("UPDATE bots SET parent_bot_id=? WHERE id=?", f.mgr, f.e2)
	if f.scope(f.spec).Allows(f.e2) {
		t.Fatal("child executor is not dispatchable")
	}
	f.exec("UPDATE bots SET parent_bot_id=NULL WHERE id=?", f.e2)
	f.switchDispatch(false)
	if f.scope(f.spec) != nil {
		t.Fatal("cluster_manager_only once the switch is off")
	}
	if f.scope(f.mgr) == nil {
		t.Fatal("manager keeps its scope")
	}
	if f.scope(f.e1) != nil {
		t.Fatal("executor")
	}
}

func TestAPendingSpecialistClusterRequestMovesWhileOnAndFailsOnceOff(t *testing.T) {
	f := newSpecFx(t)
	rid := db.NewULID()
	f.insertRequest(rid, f.spec, f.e1, "gc-key", "haiku")
	if got := f.claim(rid, f.e1, "haiku"); got != nil {
		t.Fatal(*got)
	}
	f.status(f.e2, "idle")
	if got := f.claim(rid, f.e1, "haiku"); got == nil || *got != f.e2 {
		t.Fatal(got)
	}
	rid2 := db.NewULID()
	f.insertRequest(rid2, f.spec, f.e1, "gc-key2", "haiku")
	f.switchDispatch(false)
	if got := f.claim(rid2, f.e1, "haiku"); got != nil {
		t.Fatal(*got)
	}
	if state, to, _ := f.state(rid2); state != "failed" || to != f.e1 {
		t.Fatal(state, to)
	}
}

type rescopeFx struct {
	*env
	mgr, spec, deputy, e1, e2, e3 string
}

func newRescopeFx(t *testing.T) rescopeFx {
	e := newEnv(t)
	e.expert()
	member := func(name, role string, track *string, status string) string {
		id := e.claudeBot(name)
		e.exec("UPDATE bots SET role=?, track=?, model='claude-haiku-5-5' WHERE id=?", role, track, id)
		if status != "" {
			run := e.fakeRun(id)
			e.exec("UPDATE runs SET state='running', agent_status=?, runtime_role_policy=? WHERE id=?", status, e.pid+":local:expert:"+role, run)
		}
		return id
	}
	f := rescopeFx{env: e}
	f.mgr = member("rs-mgr", "manager", nil, "idle")
	f.spec = member("rs-spec", "specialist", sp("db"), "idle")
	f.deputy = member("rs-deputy", "advisor", nil, "idle")
	f.e1 = member("rs-e1", "executor", nil, "working")
	f.e2 = member("rs-e2", "executor", nil, "working")
	f.e3 = member("rs-e3", "executor", nil, "")
	e.exec("UPDATE projects SET deputy_bot_id=?, deputy_after_sec=60 WHERE id=?", f.deputy, e.pid)
	e.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,redirected_from,redirected_at) VALUES('rs-redir',?,?,'rs-redir','q','[]','delivered',?,?,?)",
		f.spec, f.deputy, db.Now(), f.mgr, db.Now())
	if !e.deps.Deputy.Acting(e.ctx, f.deputy) {
		t.Fatal("deputy must be acting")
	}
	cs := e.clusters()
	if len(cs) != 1 || cs[0].Name != "haiku" || len(cs[0].Members) != 3 {
		t.Fatal("fixture 要成一個三顆成員的 haiku 群集", ids(cs))
	}
	return f
}

func (f rescopeFx) dispatch(from string) (string, string) {
	f.t.Helper()
	to := f.e2
	if from == f.spec {
		to = f.e1
	}
	rid := db.NewULID()
	f.insertRequest(rid, from, to, "rs-"+from, "haiku")
	var raw string
	f.row("SELECT cluster_key FROM relay_requests WHERE id=?", []any{rid}, &raw)
	k, ok := ParseClusterKey(raw)
	if !ok || k.ProjectID != f.pid || !strings.Contains(k.Model, "haiku") {
		f.t.Fatal(raw)
	}
	return rid, to
}

func (f rescopeFx) change(who, c string) {
	switch c {
	case "demote":
		f.exec("UPDATE bots SET role='executor', track=NULL WHERE id=?", who)
	case "delete":
		f.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), who)
	case "switch-off":
		f.exec("UPDATE projects SET specialist_dispatch=0 WHERE id=?", f.pid)
	case "end-acting":
		f.exec("UPDATE relay_requests SET state='answered', answered_at=? WHERE id='rs-redir'", db.Now())
	}
}

func (f rescopeFx) sender(s string) string {
	switch s {
	case "specialist":
		return f.spec
	case "deputy":
		return f.deputy
	}
	return f.mgr
}

func TestASenderThatLostItsAuthorityNeitherMovesNorStartsMembers(t *testing.T) {
	for _, c := range [][2]string{{"specialist", "demote"}, {"specialist", "delete"}, {"specialist", "switch-off"}, {"deputy", "end-acting"}, {"deputy", "demote"}} {
		f := newRescopeFx(t)
		from := f.sender(c[0])
		rid, to := f.dispatch(from)
		f.change(from, c[1])
		other := f.e1
		if to == f.e1 {
			other = f.e2
		}
		f.status(other, "idle")
		if got := f.claim(rid, to, "haiku"); got != nil {
			t.Fatal(c, *got)
		}
		state, nowTo, errText := f.state(rid)
		if state != "failed" || nowTo != to || errText == nil || !strings.Contains(*errText, "may no longer dispatch") {
			t.Fatal(c, state, nowTo, errText)
		}

		f = newRescopeFx(t)
		from = f.sender(c[0])
		rid, to = f.dispatch(from)
		f.change(from, c[1])
		if got := f.claim(rid, to, "haiku"); got != nil {
			t.Fatal(c, *got)
		}
		if state, _, _ := f.state(rid); state != "failed" {
			t.Fatal(c, state)
		}
		time.Sleep(50 * time.Millisecond)
		if f.starter.n() != 0 {
			t.Fatal(c, "不得替失去權限的發起者啟動成員")
		}
	}
}

func TestSendersThatKeepTheirAuthorityBehaveAsBefore(t *testing.T) {
	for _, s := range []string{"manager", "deputy", "specialist"} {
		f := newRescopeFx(t)
		rid, to := f.dispatch(f.sender(s))
		if got := f.claim(rid, to, "haiku"); got != nil {
			t.Fatal(s, *got)
		}
		if state, _, _ := f.state(rid); state != "pending" {
			t.Fatal(s, state)
		}
		if !eventually(func() bool { return f.starter.n() > 0 }) || f.starter.calls[0] != f.e3 {
			t.Fatal(s, "有權限的發起者照舊自動啟動停著的成員")
		}
	}
}

func TestAutoSelectorPersistsItsClusterForPendingClaims(t *testing.T) {
	f := newRescopeFx(t)
	f.status(f.e2, "idle")
	cheap := filterTier(f.executors(), "cheap")
	if got := idOf(PickBestMember(cheap, nil)); got != f.e2 {
		t.Fatal(got)
	}
	f.status(f.e2, "working")
	f.insertRequest("auto-r", f.mgr, f.e2, "auto-route-key", "auto:cheap")
	var cluster string
	var key *string
	f.row("SELECT cluster,cluster_key FROM relay_requests WHERE id='auto-r'", nil, &cluster, &key)
	if cluster != "auto:cheap" || key != nil {
		t.Fatal(cluster, key)
	}
	f.status(f.e1, "idle")
	if got := f.claim("auto-r", f.e2, "auto:cheap"); got == nil || *got != f.e1 {
		t.Fatal(got)
	}
}

func TestClaimTargetCollisionIsDistinguishedFromNoMember(t *testing.T) {
	t.Parallel()
	f := newRescopeFx(t)
	f.status(f.e1, "idle")
	f.insertRequest("coll-a", f.mgr, f.e1, "same-key", "haiku")
	f.insertRequest("coll-b", f.mgr, f.e2, "same-key", "haiku")
	got, err := f.deps.ClaimTarget(f.ctx, "coll-b", f.e2, "haiku")
	if got != nil || !errors.Is(err, ports.ErrClaimCollision) {
		t.Fatalf("collision must be its own error, got %v %v", got, err)
	}
}

func TestMissingDepsAreRefused(t *testing.T) {
	e := newEnv(t)
	for _, d := range []*Deps{nil, {Store: e.store}, {Store: e.store, Quotas: e.quotas, Identities: noIdentities{}, FiveHour: fiveHourSet{}}} {
		if _, err := d.ProjectExecutors(e.ctx, e.pid); err == nil {
			t.Fatal("must refuse")
		}
		if _, err := d.ClaimTarget(e.ctx, "r", "b", "haiku"); err == nil {
			t.Fatal("must refuse")
		}
		if d.MemberIdle(e.ctx, "b") {
			t.Fatal("idle")
		}
	}
}

func TestDispatchableSQLSuffixes(t *testing.T) {
	if !strings.HasSuffix(sqlDispatchable, "('claude-api','openai-api')"+sqlDispatchableTail) {
		t.Error("api_kinds_sql changed")
	}
	if !strings.HasSuffix(sqlLiveBotIDs, " FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at") {
		t.Error("live_bots changed")
	}
}

func TestMemberQueueCountsQueuedTurnsAndPendingRelaysOnce(t *testing.T) {
	e := newEnv(t)
	e.expert()
	mgr := e.expertMember("mgr-queue", "manager", "idle")
	a := e.expertMember("queue-a", "executor", "working")
	b := e.expertMember("queue-b", "executor", "working")
	queueOf := func(id string) int {
		t.Helper()
		m := memberByID(e.executors(), id)
		if m == nil {
			t.Fatalf("%s is not a project executor", id)
		}
		return m.Queue
	}
	var runA string
	e.row("SELECT id FROM runs WHERE bot_id=?", []any{a}, &runA)
	convA := db.NewULID()
	e.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", convA, a, db.Now())
	e.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'web','queued','pending',?)", db.NewULID(), convA, runA, db.Now())
	if got := queueOf(a); got != 1 {
		t.Fatalf("a queued turn: queue %d, want 1", got)
	}
	e.insertRequest("rq-queue-1", mgr, b, "crid-queue-1", "")
	if got := queueOf(b); got != 1 {
		t.Fatalf("a pending relay with no turn: queue %d, want 1", got)
	}
	var runB string
	e.row("SELECT id FROM runs WHERE bot_id=?", []any{b}, &runB)
	convB := db.NewULID()
	turnB := db.NewULID()
	e.exec("INSERT INTO conversations(id,bot_id,created_at) VALUES(?,?,?)", convB, b, db.Now())
	e.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at) VALUES(?,?,?,'external','queued','pending','relay-request:rq-queue-1',?)", turnB, convB, runB, db.Now())
	if got := queueOf(b); got != 1 {
		t.Fatalf("a relay whose turn already exists: queue %d, want 1 (no double count)", got)
	}
	e.exec("UPDATE relay_requests SET to_turn_id=? WHERE id=?", turnB, "rq-queue-1")
	e.exec("UPDATE turns SET status='in_flight' WHERE id=?", turnB)
	e.exec("UPDATE turns SET status='completed' WHERE id=?", turnB)
	if got := queueOf(b); got != 0 {
		t.Fatalf("a delivered and finished relay: queue %d, want 0", got)
	}
}
