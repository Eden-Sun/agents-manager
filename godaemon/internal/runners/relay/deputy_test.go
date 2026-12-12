package relay

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type deputyFx struct {
	*env
	manager, deputy, worker, asker string
	queue                          *fakeQueue
}

func newDeputyFx(t *testing.T) *deputyFx {
	e := newEnv(t)
	e.exec("UPDATE projects SET mode='expert' WHERE id=?", e.pid)
	f := &deputyFx{env: e, queue: &fakeQueue{}}
	var ids []string
	for _, nr := range [][2]string{{"dep-mgr", "manager"}, {"dep-deputy", "advisor"}, {"dep-worker", "executor"}, {"dep-asker", "specialist"}} {
		id := e.bot(nr[0], "claude")
		var track any
		if nr[1] == "specialist" {
			track = "t1"
		}
		e.exec("UPDATE bots SET role=?, track=? WHERE id=?", nr[1], track, id)
		run := e.run(id)
		e.exec("UPDATE runs SET runtime_role_policy=? WHERE id=?", e.pid+":local:expert:"+nr[1], run)
		ids = append(ids, id)
	}
	e.exec("UPDATE projects SET deputy_bot_id=?, deputy_after_sec=60 WHERE id=?", ids[1], e.pid)
	f.manager, f.deputy, f.worker, f.asker = ids[0], ids[1], ids[2], ids[3]
	e.deps.Turns = f.queue
	return f
}

func (f *deputyFx) status(bot, s string) {
	f.exec("UPDATE runs SET agent_status=? WHERE bot_id=? AND state='running'", s, bot)
}

func (f *deputyFx) request(age time.Duration, key string) string {
	id := db.NewULID()
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,?,'請幫忙看一下','[]','pending',?)", id, f.asker, f.manager, key, iso(-age))
	return id
}

func (f *deputyFx) target(id string) (string, *string) {
	to := f.str("SELECT to_bot_id FROM relay_requests WHERE id=?", id)
	return *to, f.str("SELECT redirected_from FROM relay_requests WHERE id=?", id)
}

func decode(t *testing.T, raw string) any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func lcReason(err error) (any, any) {
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcBadValue {
		return nil, nil
	}
	return lc.Body["reason"], lc.Body["min"]
}

func TestPatchEnforcesTheMinimumThreshold(t *testing.T) {
	t.Parallel()
	if d, err := ParsePatch(decode(t, "null")); err != nil || d != nil {
		t.Fatalf("null = %v %v", d, err)
	}
	d, err := ParsePatch(decode(t, `{"bot_id":"b1"}`))
	if err != nil || d.BotID != "b1" || d.AfterSec != DeputyDefaultAfterSec {
		t.Fatalf("default = %+v %v", d, err)
	}
	if d, _ := ParsePatch(decode(t, `{"bot_id":"b1","after_sec":60}`)); d == nil || d.AfterSec != 60 {
		t.Fatalf("60 = %+v", d)
	}
	for _, bad := range []string{`{"bot_id":"b1","after_sec":59}`, `{"bot_id":"b1","after_sec":0}`} {
		_, err := ParsePatch(decode(t, bad))
		if r, m := lcReason(err); r != "deputy_after_sec_too_small" || m != DeputyMinAfterSec {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	for _, bad := range []string{`{"bot_id":"b1","after_sec":"x"}`, `{"after_sec":100}`, `"b1"`, `{"bot_id":"b1","after_sec":60.0}`, `{"bot_id":"b1","after_sec":-1}`, `{"bot_id":"b1","after_sec":4294967296}`} {
		if _, err := ParsePatch(decode(t, bad)); err == nil {
			t.Fatalf("%s accepted", bad)
		} else if r, _ := lcReason(err); r == nil {
			t.Fatalf("%s: not a bad value: %v", bad, err)
		}
	}
	if _, err := ParsePatch(map[string]any{"bot_id": "b1", "after_sec": float64(120)}); err == nil {
		t.Fatal("a float64 from encoding/json must not pass as an integer")
	}
	if d, err := ParsePatch(map[string]any{"bot_id": "b1", "after_sec": json.Number("4294967295")}); err != nil || d.AfterSec != 4294967295 {
		t.Fatalf("u32 max = %+v %v", d, err)
	}
}

func TestOnlyAdvisorsAndSpecialistsOfAnExpertProjectCanBeDeputy(t *testing.T) {
	t.Parallel()
	f := newDeputyFx(t)
	cfg := func(id string) DeputyCfg { return DeputyCfg{BotID: id, AfterSec: 180} }
	if err := f.deps.ValidateTarget(f.ctx, f.pid, true, cfg(f.deputy)); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.ValidateTarget(f.ctx, f.pid, true, cfg(f.asker)); err != nil {
		t.Fatal("specialist", err)
	}
	for _, bad := range []string{f.manager, f.worker} {
		if r, _ := lcReason(f.deps.ValidateTarget(f.ctx, f.pid, true, cfg(bad))); r != "deputy_role_invalid" {
			t.Fatalf("%s accepted", bad)
		}
	}
	if f.deps.ValidateTarget(f.ctx, f.pid, false, cfg(f.deputy)) == nil {
		t.Fatal("not an expert project")
	}
	if f.deps.ValidateTarget(f.ctx, f.pid, true, cfg("missing")) == nil {
		t.Fatal("missing bot")
	}
	f.exec("INSERT INTO projects(id,path,label,created_at,mode) VALUES('other','/tmp/other','o',?,'expert')", db.Now())
	if f.deps.ValidateTarget(f.ctx, "other", true, cfg(f.deputy)) == nil {
		t.Fatal("bot of another project")
	}
	var nilDeps *Deps
	var lc *ports.LcError
	if err := nilDeps.ValidateTarget(f.ctx, f.pid, true, cfg(f.deputy)); !errors.As(err, &lc) || lc.Kind != ports.LcUpstream {
		t.Fatalf("unwired deps must refuse as upstream: %v", err)
	}
}

func TestWaitingRequestsMoveToTheDeputyOnlyWhenTheManagerIsBusyAndTheDeputyIsFree(t *testing.T) {
	t.Parallel()
	f := newDeputyFx(t)
	old := f.request(120*time.Second, "k-old")
	young := f.request(5*time.Second, "k-young")
	f.status(f.manager, "idle")
	f.deps.DeputySweep(f.ctx)
	if to, from := f.target(old); to != f.manager || from != nil {
		t.Fatalf("idle manager: %s %v", to, from)
	}
	f.status(f.manager, "working")
	f.status(f.deputy, "working")
	f.deps.DeputySweep(f.ctx)
	if to, _ := f.target(old); to != f.manager {
		t.Fatal("busy deputy must not take it")
	}
	f.status(f.deputy, "idle")
	f.deps.DeputySweep(f.ctx)
	if to, from := f.target(old); to != f.deputy || from == nil || *from != f.manager {
		t.Fatalf("redirect: %s %v", to, from)
	}
	if to, from := f.target(young); to != f.manager || from != nil {
		t.Fatal("還沒到門檻")
	}
	f.exec("UPDATE relay_requests SET created_at=? WHERE id=?", iso(-300*time.Second), young)
	f.deps.DeputySweep(f.ctx)
	if to, _ := f.target(young); to != f.manager {
		t.Fatal("the deputy already holds an open redirect")
	}
	f.exec("UPDATE relay_requests SET state='answered' WHERE id=?", old)
	f.exec("INSERT INTO turns(id,conversation_id,origin,client_request_id,status,delivery,delivery_verified,created_at) VALUES(?,?,'web',?,'queued','pending',0,?)", db.NewULID(), f.conv(f.manager), "relay-request:"+young, db.Now())
	f.deps.DeputySweep(f.ctx)
	if to, _ := f.target(young); to != f.manager {
		t.Fatal("管理者那邊已經排進去了")
	}
}

func TestAMissingOrInvalidDeputyRedirectsNothing(t *testing.T) {
	t.Parallel()
	f := newDeputyFx(t)
	id := f.request(600*time.Second, "k")
	f.status(f.manager, "working")
	f.exec("UPDATE bots SET role='executor' WHERE id=?", f.deputy)
	f.deps.DeputySweep(f.ctx)
	if to, _ := f.target(id); to != f.manager {
		t.Fatal("executor deputy")
	}
	f.exec("UPDATE bots SET role='advisor', manager_use=0 WHERE id=?", f.deputy)
	f.deps.DeputySweep(f.ctx)
	if to, _ := f.target(id); to != f.manager {
		t.Fatal("manager_use 關掉的成員不接")
	}
}

func TestRedirectedRequestsMakeTheDeputyActingWithDispatchRightsButNotStopOrManager(t *testing.T) {
	t.Parallel()
	f := newDeputyFx(t)
	id := f.request(600*time.Second, "k")
	if f.deps.Acting(f.ctx, f.deputy) {
		t.Fatal("not acting before a redirect")
	}
	f.status(f.manager, "working")
	f.deps.DeputySweep(f.ctx)
	if to, _ := f.target(id); to != f.deputy {
		t.Fatal("not redirected")
	}
	if ok, err := f.deps.RedirectedOpen(f.ctx, f.asker, f.deputy); err != nil || !ok {
		t.Fatalf("redirected_open = %v %v", ok, err)
	}
	if !f.deps.Acting(f.ctx, f.deputy) {
		t.Fatal("acting")
	}
	load := func(id string) db.Bot {
		b, err := loadBot(f.ctx, mustConn(f.env), id)
		if err != nil || b == nil {
			t.Fatal(err)
		}
		return db.Bot{ID: b.ID, ProjectID: b.ProjectID, ParentBotID: b.Parent, DeletedAt: b.DeletedAt, Role: b.Role, ManagerUse: b.ManagerUse}
	}
	worker, manager := load(f.worker), load(f.manager)
	parts := func(bot, sub string) []string { return []string{"api", "bots", bot, sub} }
	if !f.deps.MayRestart(f.ctx, f.deputy, "POST", parts(f.worker, "restart"), worker) || !f.deps.MayRestart(f.ctx, f.deputy, "POST", parts(f.worker, "start"), worker) {
		t.Fatal("acting deputy may start/restart members")
	}
	if !f.deps.MayRestart(f.ctx, f.deputy, "PATCH", []string{"api", "bots", f.worker}, worker) {
		t.Fatal("acting deputy may patch members")
	}
	if f.deps.MayRestart(f.ctx, f.deputy, "POST", parts(f.worker, "stop"), worker) {
		t.Fatal("stop")
	}
	if f.deps.MayRestart(f.ctx, f.deputy, "POST", parts(f.manager, "restart"), manager) {
		t.Fatal("manager")
	}
	self := load(f.deputy)
	if f.deps.MayRestart(f.ctx, f.deputy, "PATCH", []string{"api", "bots", f.deputy}, self) {
		t.Fatal("self")
	}
	f.exec("UPDATE relay_requests SET state='answered' WHERE id=?", id)
	if f.deps.Acting(f.ctx, f.deputy) || f.deps.MayRestart(f.ctx, f.deputy, "POST", parts(f.worker, "restart"), worker) {
		t.Fatal("rights end with the redirect")
	}
}

func mustConn(e *env) db.CoreConn {
	var out db.CoreConn
	_ = e.store.Read(func(q db.CoreConn) error { out = q; return nil })
	return out
}

func TestTheDigestListsWhoAskedAndWhatTheDeputyAnswered(t *testing.T) {
	t.Parallel()
	s := func(v string) *string { return &v }
	text := ComposeDigest([]DigestRow{
		{ID: "r1", From: s("asker"), Text: "請幫忙看一下", State: "notified", Reply: s("已看過，沒問題\n可以合併")},
		{ID: "r2", Text: strings.Repeat("x", 200), State: "failed", Error: s("target turn unavailable")},
		{ID: "r3", From: s("b"), Text: "q", State: "answered"},
	})
	for _, want := range []string{"1. asker 問：請幫忙看一下 → 回覆：已看過，沒問題 可以合併", "失敗（target turn unavailable）", "3. b 問：q → 已處理，沒有擷取到回覆文字"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	if !strings.HasPrefix(text, "你回合中時，副管理者代你處理了 3 件請求：") || !strings.Contains(text, "2. ? 問：") || !strings.Contains(text, "…") {
		t.Fatal(text)
	}
	if strings.Contains(text, strings.Repeat("x", 100)) {
		t.Fatal("原文只留前 80 字")
	}
}

func TestDigestIsSentOnceTheManagerIsIdleAndNeverTwice(t *testing.T) {
	t.Parallel()
	f := newDeputyFx(t)
	id := f.request(600*time.Second, "k")
	f.status(f.manager, "working")
	f.deps.DeputySweep(f.ctx)
	f.exec("UPDATE relay_requests SET state='answered' WHERE id=?", id)
	f.deps.DeputySweep(f.ctx)
	if f.str("SELECT digest_at FROM relay_requests WHERE id=?", id) != nil || f.queue.n() != 0 {
		t.Fatal("manager still working: no digest")
	}
	f.status(f.manager, "idle")
	f.queue.err = ports.NewLcConflict("busy", nil)
	f.deps.DeputySweep(f.ctx)
	if f.str("SELECT digest_at FROM relay_requests WHERE id=?", id) != nil {
		t.Fatal("a conflict must not mark the digest")
	}
	f.queue.err = nil
	f.deps.DeputySweep(f.ctx)
	if f.queue.n() != 1 {
		t.Fatalf("calls = %d", f.queue.n())
	}
	c := f.queue.calls[0]
	if c.Bot != f.manager || c.Class != ports.QueueClassDaemonNotice || c.CRID != DigestPrefix+id || c.From == nil || *c.From != f.deputy {
		t.Fatalf("call = %+v", c)
	}
	if !strings.Contains(c.Text, "副管理者代你處理了 1 件請求") || !strings.Contains(c.Text, "請幫忙看一下") {
		t.Fatal(c.Text)
	}
	first := f.str("SELECT digest_at FROM relay_requests WHERE id=?", id)
	if first == nil {
		t.Fatal("排進去才記 digest_at")
	}
	f.deps.DeputySweep(f.ctx)
	second := f.str("SELECT digest_at FROM relay_requests WHERE id=?", id)
	if f.queue.n() != 1 || second == nil || *first != *second {
		t.Fatal("同一則不會再摘要一次")
	}
}

type fakeLedger struct {
	mu        sync.Mutex
	redirects [][5]string
	lines     []string
	err       error
}

func (l *fakeLedger) RedirectToDeputy(_ context.Context, pid, mgr, dep, req, text string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.redirects = append(l.redirects, [5]string{pid, mgr, dep, req, text})
	return l.err
}

func (l *fakeLedger) DigestLines(_ context.Context, pid, dep string) ([]string, error) {
	return l.lines, l.err
}

func TestRedirectAndDigestCarryTheLedgerAndALedgerFailureDoesNotBlock(t *testing.T) {
	t.Parallel()
	f := newDeputyFx(t)
	led := &fakeLedger{lines: []string{"【副已完成且已回覆】", "- L1 x"}}
	f.deps.Ledger = led
	id := f.request(600*time.Second, "k-ledger")
	f.status(f.manager, "working")
	f.deps.DeputySweep(f.ctx)
	if len(led.redirects) != 1 || led.redirects[0] != [5]string{f.pid, f.manager, f.deputy, id, "請幫忙看一下"} {
		t.Fatalf("redirects = %v", led.redirects)
	}
	f.exec("UPDATE relay_requests SET state='answered' WHERE id=?", id)
	f.status(f.manager, "idle")
	f.deps.DeputySweep(f.ctx)
	if f.queue.n() != 1 || !strings.HasSuffix(f.queue.calls[0].Text, "\n【副已完成且已回覆】\n- L1 x") {
		t.Fatalf("calls = %+v", f.queue.calls)
	}

	g := newDeputyFx(t)
	g.deps.Ledger = &fakeLedger{err: errors.New("ledger down"), lines: []string{"never"}}
	id2 := g.request(600*time.Second, "k2")
	g.status(g.manager, "working")
	g.deps.DeputySweep(g.ctx)
	if to, _ := g.target(id2); to != g.deputy {
		t.Fatal("a ledger failure must not undo the redirect")
	}
	g.exec("UPDATE relay_requests SET state='answered' WHERE id=?", id2)
	g.status(g.manager, "idle")
	g.deps.DeputySweep(g.ctx)
	if g.queue.n() != 1 || strings.Contains(g.queue.calls[0].Text, "never") {
		t.Fatalf("calls = %+v", g.queue.calls)
	}
}

func TestDeputyWithoutTurnOpsQueuesNothingAndMarksNothing(t *testing.T) {
	t.Parallel()
	f := newDeputyFx(t)
	f.deps.Turns = nil
	id := f.request(600*time.Second, "k")
	f.status(f.manager, "working")
	f.deps.DeputySweep(f.ctx)
	f.exec("UPDATE relay_requests SET state='answered' WHERE id=?", id)
	f.status(f.manager, "idle")
	f.deps.DeputySweep(f.ctx)
	if f.str("SELECT digest_at FROM relay_requests WHERE id=?", id) != nil {
		t.Fatal("digest_at without a queued notice")
	}
	var nilDeps *Deps
	nilDeps.DeputySweep(f.ctx)
	if nilDeps.Acting(f.ctx, f.deputy) {
		t.Fatal("nil deps must not grant acting rights")
	}
}

func TestDeputySQLMatchesTheRustFileVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../daemon/src/runners/relay_deputy.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, stmt := range map[string]string{
		"sqlRedirectedOpen": sqlRedirectedOpen, "sqlActing": sqlActing, "sqlRunStatus": sqlRunStatus,
		"sqlDeputyProjects": sqlDeputyProjects, "sqlDigestManagers": sqlDigestManagers, "sqlProjectManager": sqlProjectManager,
		"sqlDeputyOK": sqlDeputyOK, "sqlDeputyBusy": sqlDeputyBusy, "sqlRedirectCands": sqlRedirectCands,
		"sqlBotProject": sqlBotProject, "sqlRedirectMove": sqlRedirectMove, "sqlDigestRowsTmpl": sqlDigestRowsTmpl,
		"sqlRequestTarget": sqlRequestTarget, "sqlMarkDigested": sqlMarkDigested,
	} {
		if !strings.Contains(rust, stmt) {
			t.Errorf("%s is not verbatim in relay_deputy.rs:\n%s", name, stmt)
		}
	}
	for _, c := range []string{"const REDIRECT_PER_SWEEP: usize = 1;", "const DIGEST_MAX: usize = 10;", `const DIGEST_PREFIX: &str = "relay-deputy-digest:";`} {
		if !strings.Contains(rust, c) {
			t.Errorf("constant drifted: %s", c)
		}
	}
	cfg, err := os.ReadFile("../../../../crates/am-config/src/lib.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfg), "pub const DEPUTY_MIN_AFTER_SEC: u32 = 60;") || !strings.Contains(string(cfg), "pub const DEPUTY_DEFAULT_AFTER_SEC: u32 = 180;") {
		t.Error("deputy thresholds drifted from am-config")
	}
}

func TestCapUnreadableWarningMarkerSurvivesDeputyRedirect(t *testing.T) {
	f := newDeputyFx(t)
	id := f.request(120*time.Second, "cap-wait")
	f.exec("UPDATE relay_requests SET error='previous error' WHERE id=?", id)
	if err := CapUnreadable(f.ctx, f.store, id); err != nil {
		t.Fatal(err)
	}
	f.status(f.manager, "working")
	f.deps.DeputySweep(f.ctx)
	if to, _ := f.target(id); to != f.deputy {
		t.Fatalf("not redirected: %s", to)
	}
	got := f.str("SELECT error FROM relay_requests WHERE id=?", id)
	if got == nil || *got != capUnreadablePrefix+"previous error" {
		t.Fatalf("error=%v", got)
	}
	if err := CapReadable(f.ctx, f.store, id); err != nil {
		t.Fatal(err)
	}
	got = f.str("SELECT error FROM relay_requests WHERE id=?", id)
	if got == nil || *got != "previous error" {
		t.Fatalf("restored error=%v", got)
	}
}
