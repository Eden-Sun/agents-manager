package relay

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeSessions struct{ m map[string]string }

func (f fakeSessions) SessionForHost(_ context.Context, host string) (string, bool) {
	s, ok := f.m[host]
	return s, ok
}

type relayHooks struct {
	fakeSessions
	mu    sync.Mutex
	calls []string
}

func (h *relayHooks) note(c string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, c)
}

func (h *relayHooks) n() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func (h *relayHooks) LockBot(context.Context, string) func()               { h.note("lock"); return func() {} }
func (h *relayHooks) EmitMessageAdded(context.Context, string, db.Message) { h.note("emit") }
func (h *relayHooks) TurnChanged(context.Context, string)                  { h.note("turn") }
func (h *relayHooks) ArmProgress(context.Context, string, string, string)  { h.note("arm") }
func (h *relayHooks) MarkRunExited(context.Context, string, string)        { h.note("exited") }
func (h *relayHooks) SweepDeadPanes(context.Context)                       { h.note("sweep") }
func (h *relayHooks) PaneGone(context.Context, db.Run) bool                { h.note("gone"); return true }
func (h *relayHooks) IsSlashCommand(string) bool                           { return false }
func (h *relayHooks) ScreensFor(context.Context, db.Run) (live.Screens, string, bool) {
	h.note("screens")
	return nil, "", false
}
func (h *relayHooks) DismissCompletion(context.Context, live.Screens, string, string, string, string) (bool, error) {
	h.note("dismiss")
	return false, nil
}

type watchSpy struct {
	*live.Relay
	mu       sync.Mutex
	resolved []string
}

func (w *watchSpy) OnResolvedAnnounce(ctx context.Context, fromBot, fromTurn, text string, run *db.Run) {
	w.mu.Lock()
	w.resolved = append(w.resolved, fromBot+"|"+fromTurn+"|"+text+"|"+run.ID)
	w.mu.Unlock()
	w.Relay.OnResolvedAnnounce(ctx, fromBot, fromTurn, text, run)
}

type announceFix struct {
	*env
	path   string
	hooks  *relayHooks
	watch  *watchSpy
	relays *agentrelay.Store
	policy *fakePolicy
	emits  []string
}

func newAnnounce(t *testing.T) *announceFix {
	t.Helper()
	store, path := testdb.ShadowStore(t, "")
	e := &env{t: t, ctx: context.Background(), store: store, pid: "p"}
	f := &announceFix{env: e, path: path, hooks: &relayHooks{fakeSessions: fakeSessions{m: map[string]string{"local": "test"}}},
		relays: agentrelay.New(portstest.NewFakeClock(0)), policy: &fakePolicy{}}
	f.watch = &watchSpy{Relay: live.NewRelay(store, f.hooks, appstate.NewBackground())}
	e.deps = &Deps{Store: store, Locks: NewLocks(), Policy: f.policy, Watch: f.watch, Sessions: f.hooks.fakeSessions, Relays: f.relays,
		Emit: func(kind string, _ map[string]any) { f.emits = append(f.emits, kind) }}
	return f
}

func (f *announceFix) flow() {
	f.t.Helper()
	if _, err := store.GetOrInit(f.ctx, f.store); err != nil {
		f.t.Fatal(err)
	}
	f.exec("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", db.Now())
	for _, b := range [][2]string{{"patrol", "AGM"}, {"resp", "AGM-responder"}, {"w1", "fixer"}, {"w2", "builder"}} {
		f.exec("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,'p',?,'claude','cc0',?,?)", b[0], b[1], "tok-"+b[0], db.Now())
	}
	if err := store.SetEnv(f.ctx, f.store, "patrol", "p", "/tmp"); err != nil {
		f.t.Fatal(err)
	}
	if err := store.SetRoleEnv(f.ctx, f.store, store.RoleResponder, "resp", "p", "/tmp"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *announceFix) plainProject() {
	f.exec("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','p',?)", db.Now())
}

func (f *announceFix) bot(id, name string) {
	f.exec("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,'p',?,'claude','cc0',?,?)", id, name, "tok-"+id, db.Now())
}

func (f *announceFix) fakeRun(bot string) string {
	id := db.NewULID()
	f.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,pane_id) VALUES(?,?,'running','idle',?,?)", id, bot, db.Now(), "pane-"+bot)
	return id
}

func (f *announceFix) announce(to, text string) SpawnResult {
	_ = f.store.Write(f.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(f.ctx, "INSERT INTO runs (id,bot_id,state,agent_status,started_at,pane_id) SELECT ?,id,'running','idle',?,id FROM bots WHERE id=? AND NOT EXISTS (SELECT 1 FROM runs WHERE bot_id=? AND state='running')",
			"relay-run-"+to, db.Now(), to, to)
		return err
	})
	run := "relay-run-" + to
	if r, err := f.deps.activeRun(f.ctx, to); err == nil && r != nil {
		run = r.ID
	}
	delivery := "delivery-" + to + "-" + text
	h := http.Header{}
	h.Set("X-AM-Bot-Token", "tok-w1")
	return f.deps.RelayAnnounce(f.ctx, h, RelayAnnounce{BotID: "w1", ToAgent: "bot:" + to, ToBotID: &to, ToRunID: &run, DeliveryID: &delivery, Text: text})
}

func (f *announceFix) send(token string, b RelayAnnounce) SpawnResult {
	h := http.Header{}
	h.Set("X-AM-Bot-Token", token)
	return f.deps.RelayAnnounce(f.ctx, h, b)
}

func (f *announceFix) count(stmt string) int64 {
	f.t.Helper()
	var n int64
	if err := f.store.Read(func(q db.CoreConn) error {
		_, err := scanOne(f.ctx, q, stmt, nil, &n)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *announceFix) botRequests() int64 {
	return f.count("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='bot_request'")
}

func (f *announceFix) claimed(run, text string) bool {
	_, ok := f.relays.Claim("local", ports.RunID(run), text)
	return ok
}

func (f *announceFix) raw(stmt string) {
	f.t.Helper()
	conn, err := sql.Open("sqlite", "file:"+f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(stmt); err != nil {
		f.t.Fatalf("%s: %v", stmt, err)
	}
}

func body(t *testing.T, r SpawnResult) string {
	t.Helper()
	raw, err := serdejson.Marshal(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func ptr(s string) *string { return &s }

func TestExpertOrdinaryAnnounceChecksFrozenRecipientAndRole(t *testing.T) {
	f := newAnnounce(t)
	f.plainProject()
	f.bot("adv", "ordinary-advisor")
	f.bot("exe", "ordinary-executor")
	f.fakeRun("adv")
	tr := f.fakeRun("exe")
	f.policy.deny = map[[2]string]*PolicyError{{"adv", "exe"}: {Kind: DenyDenied, Reason: "advisor 不能派工給 executor"}}
	r := f.send("tok-adv", RelayAnnounce{BotID: "adv", ToAgent: "bot:exe", ToBotID: ptr("exe"), ToRunID: &tr, DeliveryID: ptr(db.NewULID()), Text: "do work"})
	if r.Status != http.StatusForbidden || !strings.Contains(r.Body["reason"].(string), "executor") {
		t.Fatalf("got %d %s", r.Status, body(t, r))
	}
	if got := body(t, r); got != `{"error":"forbidden","reason":"advisor 不能派工給 executor"}` {
		t.Fatal(got)
	}
}

func TestOrdinaryAnnounceDeniesParentChildSenderToExpertOtherProject(t *testing.T) {
	f := newAnnounce(t)
	f.plainProject()
	f.exec("INSERT INTO projects(id,path,label,host,mode,created_at) VALUES('other','/tmp/other','expert','local','expert',?)", db.Now())
	f.bot("src", "ordinary-source")
	f.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('tgt','other','ordinary-target','claude','tok-tgt',?)", db.Now())
	tr := f.fakeRun("tgt")
	f.policy.deny = map[[2]string]*PolicyError{{"src", "tgt"}: {Kind: DenyDenied, Reason: "expert_cross_project"}}
	r := f.send("tok-src", RelayAnnounce{BotID: "src", ToAgent: "bot:tgt", ToBotID: ptr("tgt"), ToRunID: &tr, DeliveryID: ptr(db.NewULID()), Text: "work"})
	if r.Status != http.StatusForbidden || r.Body["reason"] != "expert_cross_project" {
		t.Fatalf("got %d %s", r.Status, body(t, r))
	}
}

func TestAnnouncePolicyOutcomesMapToRustBodies(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	for _, c := range []struct {
		err  *PolicyError
		code int
		want string
	}{
		{&PolicyError{Kind: DenyMemberDisabled, Reason: "停派"}, 403, `{"error":"forbidden","message":"停派","reason":"member_disabled"}`},
		{&PolicyError{Kind: DenyUnavailable, Reason: "db"}, 503, `{"error":"authorization_unavailable","reason":"db"}`},
	} {
		f.policy.deny = map[[2]string]*PolicyError{{"w1", "w2"}: c.err}
		r := f.announce("w2", "x")
		if r.Status != c.code || body(t, r) != c.want {
			t.Fatalf("got %d %s, want %d %s", r.Status, body(t, r), c.code, c.want)
		}
	}
}

func TestRelayRoleRoutingSurvivesRenameAndDoesNotFollowTheOldName(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	f.exec("UPDATE bots SET name='renamed-role' WHERE id='resp'")
	f.exec("UPDATE bots SET name='AGM-responder' WHERE id='w2'")
	r := f.announce("resp", "交辦給穩定的角色身份")
	if r.Status != http.StatusOK || r.Body["routed"] != "responder" || f.botRequests() != 1 {
		t.Fatalf("got %d %s, requests %d", r.Status, body(t, r), f.botRequests())
	}
	r = f.announce("w2", "交辦給重用舊顯示名稱的一般 bot")
	if r.Status != http.StatusOK || body(t, r) != `{"to_pane_id":"w2"}` {
		t.Fatalf("got %d %s", r.Status, body(t, r))
	}
	if f.botRequests() != 1 {
		t.Fatal("一般 bot 不能因為同名被攔入角色佇列")
	}
}

func TestRelayANameOnlyRequestIsUnknownEvenIfARoleHasThatName(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "AGM", Text: "不能用角色暱稱猜收件人", DeliveryID: ptr("nr-name-only")})
	if r.Status != http.StatusForbidden || body(t, r) != `{"error":"relay_target_unverified","message":"無法確認目標 bot，請使用 bot ID"}` {
		t.Fatalf("got %d %s", r.Status, body(t, r))
	}
	if f.botRequests() != 0 {
		t.Fatal("bot request queued")
	}
}

func TestClaimPaneTargetsNeverMatchAnotherRunsAgentName(t *testing.T) {
	f := newAnnounce(t)
	f.plainProject()
	f.bot("sender", "sender")
	f.bot("target", "target")
	f.bot("stranger", "stranger")
	f.fakeRun("sender")
	run := f.fakeRun("target")
	other := f.fakeRun("stranger")
	pane := "pane-target"
	f.exec("UPDATE runs SET agent_name=? WHERE id=?", pane, other)
	got := func(target string) *db.Run {
		t.Helper()
		r, err := f.deps.relayTargetRun(f.ctx, "sender", target)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := got(pane); r == nil || r.ID != run {
		t.Fatalf("pane target resolved to %+v", r)
	}
	f.exec("UPDATE runs SET agent_name='renamed' WHERE id=?", run)
	if r := got("bot:target"); r == nil || r.ID != run {
		t.Fatalf("bot target resolved to %+v", r)
	}
	f.exec("UPDATE runs SET herdr_session='another-session' WHERE id=?", run)
	if r := got(pane); r != nil {
		t.Fatalf("a run in another session matched: %+v", r)
	}
}

func TestClaimPromptBotSelectorSurvivesRename(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	f.exec("UPDATE bots SET name='renamed-role' WHERE id='patrol'")
	f.exec("UPDATE bots SET name='AGM' WHERE id='w2'")
	f.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,pane_id) VALUES('relay-run-patrol','patrol','running','idle',?,'patrol')", db.Now())
	r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:patrol", DeliveryID: ptr("nr-claim-stable-selector"), Text: "stable selector after rename"})
	if r.Status != http.StatusOK || r.Body["routed"] != "responder" || f.botRequests() != 1 {
		t.Fatalf("got %d %s, requests %d", r.Status, body(t, r), f.botRequests())
	}
}

func TestARequestForAGMThatCannotBeQueuedIsNotSentToThePane(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	r := f.announce("w2", "幫我看一下 relay-143-plain")
	if r.Status != http.StatusOK || body(t, r) != `{"to_pane_id":"w2"}` {
		t.Fatalf("got %d %s", r.Status, body(t, r))
	}
	if !f.claimed("relay-run-w2", "幫我看一下 relay-143-plain") {
		t.Fatal("一般目標照舊記下直送")
	}
	f.raw("CREATE TRIGGER test_inbox_down BEFORE INSERT ON supervisor_inbox BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END")
	r = f.announce("patrol", "請核准重建 relay-143-queue")
	if r.Status < 500 || r.Body["routing_unavailable"] != true {
		t.Fatalf("寫不進佇列不能假裝成「不是 AGM」：%d %s", r.Status, body(t, r))
	}
	if f.claimed("relay-run-patrol", "請核准重建 relay-143-queue") {
		t.Fatal("不能退回直接打進 pane")
	}
	f.raw("DROP TRIGGER test_inbox_down")
	r = f.announce("patrol", "請核准重建 relay-143-queue")
	if r.Status != http.StatusOK || r.Body["routed"] != "responder" || f.botRequests() != 1 {
		t.Fatalf("got %d %s, requests %d", r.Status, body(t, r), f.botRequests())
	}
	f.raw("DROP TABLE supervisor_roles")
	r = f.announce("resp", "請核准重啟 relay-143-lookup")
	if r.Status < 500 {
		t.Fatalf("%d %s", r.Status, body(t, r))
	}
	if f.claimed("relay-run-resp", "請核准重啟 relay-143-lookup") {
		t.Fatal("lookup failure fell back to the pane")
	}
}

func TestATransientRelayWatchAdmissionErrorIsRetryableBeforeDirectAnnounce(t *testing.T) {
	f := newAnnounce(t)
	f.plainProject()
	to, text := "relay-610-unknown", "請重試 relay-610-admission"
	f.bot("w1", "fixer")
	f.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES (?,'p',?,'claude','target-token',?)", to, to, db.Now())
	f.raw("ALTER TABLE runs RENAME TO hidden_runs")
	r := f.announce(to, text)
	announced := f.claimed("relay-run-"+to, text)
	f.raw("ALTER TABLE hidden_runs RENAME TO runs")
	if r.Status != http.StatusServiceUnavailable || r.Body["watch_unavailable"] != true || r.Body["retryable"] != true {
		t.Fatalf("讀不到收件 run 時 shim 必須重試，不能直送：%d %s", r.Status, body(t, r))
	}
	if announced {
		t.Fatal("watcher admission 失敗時不能先宣告、放 shim 直送")
	}
	r = f.announce(to, text)
	if r.Status != http.StatusOK || body(t, r) != `{"to_pane_id":"`+to+`"}` {
		t.Fatalf("資料庫恢復後可正常重試：%d %s", r.Status, body(t, r))
	}
	if !f.claimed("relay-run-"+to, text) {
		t.Fatal("成功重試才記下直送 announce")
	}
}

func TestAWatchResolveErrorIsRetryableAndAnnouncesNothing(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	f.deps.Watch = failingResolve{f.watch}
	r := f.announce("w2", "resolve fails")
	if r.Status != http.StatusServiceUnavailable || body(t, r) != `{"detail":"no such table: runs","error":"relay_watch_unavailable","message":"收件目標狀態暫時讀不到；沒有直送，請稍後重試","retryable":true,"watch_unavailable":true}` {
		t.Fatalf("%d %s", r.Status, body(t, r))
	}
	if f.claimed("relay-run-w2", "resolve fails") || len(f.watch.resolved) != 0 {
		t.Fatal("announced after a failed admission")
	}
}

type failingResolve struct{ AnnounceWatch }

func (failingResolve) Resolve(context.Context, string, string) (*db.Run, error) {
	return nil, errors.New("no such table: runs")
}

func TestAnAnnounceToAHandedOffAgentOpensNoTurnAndTouchesNoPane(t *testing.T) {
	f := newAnnounce(t)
	f.plainProject()
	f.bot("w1", "fixer")
	f.bot("rcpt", "handoff-recipient")
	run := f.fakeRun("rcpt")
	text := "移交後的直送 relay-1460"
	if r, err := f.watch.Resolve(f.ctx, "w1", run); err != nil || r == nil {
		t.Fatalf("移交前：收件方在這顆 daemon 底下 %v %v", r, err)
	}
	f.exec("UPDATE projects SET handed_off_to = 'agm-host' WHERE id = 'p'")
	before := f.hooks.n()
	r := f.announce("rcpt", text)
	if r.Status != http.StatusForbidden {
		t.Fatalf("移交的收件方不能直送：%d %s", r.Status, body(t, r))
	}
	if f.hooks.n() != before || len(f.watch.resolved) != 0 {
		t.Fatal("不替它呼叫 herdr：不盯 pane、不補 Enter")
	}
	if n := f.count("SELECT COUNT(*) FROM turns WHERE origin='external'"); n != 0 {
		t.Fatalf("不替已移交的 bot 開 external 回合：%d", n)
	}
	if f.claimed(run, text) {
		t.Fatal("移交後缺本機歸屬證據，不標記來源")
	}
}

func TestAnnounceAuthAndEarlyExitsMatchRust(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	for _, tok := range []string{"", "tok-w2", "nope"} {
		if r := f.send(tok, RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", Text: "x"}); r.Status != 401 || body(t, r) != `{"error":"unknown bot or bad token"}` {
			t.Fatalf("token %q: %d %s", tok, r.Status, body(t, r))
		}
	}
	f.exec("UPDATE bots SET deleted_at=? WHERE id='w2'", db.Now())
	if r := f.send("tok-w2", RelayAnnounce{BotID: "w2", ToAgent: "bot:w1", Text: "x"}); r.Status != 401 {
		t.Fatalf("deleted bot: %d", r.Status)
	}
	f.exec("UPDATE bots SET deleted_at=NULL WHERE id='w2'")
	f.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,pane_id) VALUES('rw2','w2','running','idle',?,'w2')", db.Now())
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", ToBotID: ptr("patrol"), Text: "x"}); r.Status != 400 || body(t, r) != `{"error":"relay_recipient_mismatch"}` {
		t.Fatalf("mismatch: %d %s", r.Status, body(t, r))
	}
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", Text: "x"}); r.Status != 200 || body(t, r) != `{}` {
		t.Fatalf("no delivery id: %d %s", r.Status, body(t, r))
	}
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", DeliveryID: ptr("d-blank"), Text: "  "}); r.Status != 200 || body(t, r) != `{}` {
		t.Fatalf("blank text: %d %s", r.Status, body(t, r))
	}
	r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "w2:p", DeliveryID: ptr("d-pane"), Text: "pane target"})
	if r.Status != 403 {
		t.Fatalf("an unknown pane is unverified: %d %s", r.Status, body(t, r))
	}
	if len(f.watch.resolved) != 0 {
		t.Fatalf("watch opened for %v", f.watch.resolved)
	}
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", DeliveryID: ptr("d1"), Text: "first"}); body(t, r) != `{"to_pane_id":"w2"}` || len(f.watch.resolved) != 1 {
		t.Fatalf("first: %s %v", body(t, r), f.watch.resolved)
	}
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", DeliveryID: ptr("d1"), Text: "first"}); body(t, r) != `{"to_pane_id":"w2"}` || len(f.watch.resolved) != 1 {
		t.Fatalf("a repeated delivery id must not open a second watch: %s %v", body(t, r), f.watch.resolved)
	}
}

func TestAnUnreadableBotHostIsARetryableErrorAndWritesNoPaneRow(t *testing.T) {
	f := newAnnounce(t)
	f.plainProject()
	f.bot("alfa", "alfa")
	sup := &fakeSupport{}
	f.deps.Support = sup
	report := func() SpawnResult {
		h := http.Header{}
		h.Set("X-AM-Bot-Token", "tok-alfa")
		return f.deps.RelayPane(f.ctx, h, RelayPane{BotID: "alfa", PaneID: "w1-9", Purpose: " build "})
	}
	f.raw("ALTER TABLE projects RENAME TO hidden_projects")
	r := report()
	f.raw("ALTER TABLE hidden_projects RENAME TO projects")
	if r.Status != http.StatusServiceUnavailable || body(t, r) != `{"error":"bot host unreadable; retry"}` {
		t.Fatalf("%d %s", r.Status, body(t, r))
	}
	if len(sup.notes) != 0 || sup.immediate != 0 {
		t.Fatal("不能寫出任何 pane 列")
	}
	r = report()
	if r.Status != http.StatusOK || body(t, r) != `{"pane_id":"w1-9","purpose":" build "}` {
		t.Fatalf("DB 好了重送就成功：%d %s", r.Status, body(t, r))
	}
	if sup.notes["w1-9"] != "alfa" || sup.hosts["w1-9"] != "local" || sup.purposes["w1-9"] != "build" || sup.immediate != 1 {
		t.Fatalf("note %+v", sup)
	}
}

func TestRelayPaneAuthAndUnrecordedPurpose(t *testing.T) {
	f := newAnnounce(t)
	f.plainProject()
	f.bot("alfa", "alfa")
	sup := &fakeSupport{noteErr: errors.New("disk full")}
	f.deps.Support = sup
	h := http.Header{}
	if r := f.deps.RelayPane(f.ctx, h, RelayPane{BotID: "alfa", PaneID: "p"}); r.Status != 401 || body(t, r) != `{"error":"unknown bot or bad token"}` {
		t.Fatalf("%d %s", r.Status, body(t, r))
	}
	h.Set("X-AM-Bot-Token", "tok-alfa")
	if r := f.deps.RelayPane(f.ctx, h, RelayPane{BotID: "alfa", PaneID: "p"}); r.Status != 200 || body(t, r) != `{"pane_id":"p","recorded":false}` || sup.immediate != 0 {
		t.Fatalf("%d %s", r.Status, body(t, r))
	}
}

func TestRelayRoutesOnlyAcceptASetMarkedForTheirMode(t *testing.T) {
	f := newSpawn(t)
	full := func() *Deps {
		d := *f.deps
		d.Mode, d.Watch, d.Sessions, d.Relays, d.Policy = ports.ModeReplay, replayWatch{}, replaySessions{}, agentrelay.New(portstest.NewFakeClock(0)), &fakePolicy{}
		d.Hosts, d.Support, d.Herdr = replayHosts{f.hosts}, replaySupport{f.support}, nil
		return &d
	}
	if p := full().RouteProblem(); p != "" {
		t.Fatalf("a replay-marked set must be accepted: %s", p)
	}
	live := full()
	live.Mode, live.Watch, live.Sessions = ports.ModeLive, liveWatch{}, liveSessions{}
	live.Hosts, live.Support, live.Herdr = liveHosts{f.hosts}, liveSupport{f.support}, nil
	if p := live.RouteProblem(); p != "" {
		t.Fatalf("a live-marked set must be accepted in live mode: %s", p)
	}
	for name, mutate := range map[string]func(*Deps){
		"replay hosts":    func(d *Deps) { d.Hosts = replayHosts{f.hosts} },
		"replay support":  func(d *Deps) { d.Support = replaySupport{f.support} },
		"replay watch":    func(d *Deps) { d.Watch = replayWatch{} },
		"replay sessions": func(d *Deps) { d.Sessions = replaySessions{} },
		"unmarked herdr":  func(d *Deps) { d.Herdr = herdrAgents{f.herdr} },
	} {
		d := *live
		mutate(&d)
		if d.RouteProblem() == "" {
			t.Errorf("live mode accepted %s", name)
		}
	}
	var nilDeps *Deps
	if nilDeps.RouteProblem() == "" {
		t.Fatal("nil deps accepted")
	}
	for name, mutate := range map[string]func(*Deps){
		"unmarked hosts":    func(d *Deps) { d.Hosts = f.hosts },
		"unmarked support":  func(d *Deps) { d.Support = f.support },
		"unmarked herdr":    func(d *Deps) { d.Herdr = herdrAgents{f.herdr} },
		"unmarked sessions": func(d *Deps) { d.Sessions = fakeSessions{} },
		"live watch":        func(d *Deps) { d.Watch = liveWatch{} },
		"no mode":           func(d *Deps) { d.Mode = "" },
		"live mode":         func(d *Deps) { d.Mode = ports.ModeLive },
		"live mode, live ports": func(d *Deps) {
			d.Mode, d.Watch, d.Hosts, d.Support, d.Sessions = ports.ModeLive, liveWatch{}, f.hosts, f.support, fakeSessions{}
		},
		"no store":    func(d *Deps) { d.Store = nil },
		"no locks":    func(d *Deps) { d.Locks = nil },
		"no gate":     func(d *Deps) { d.Gate = nil },
		"no policy":   func(d *Deps) { d.Policy = nil },
		"no roles":    func(d *Deps) { d.Roles = nil },
		"no hosts":    func(d *Deps) { d.Hosts = nil },
		"no support":  func(d *Deps) { d.Support = nil },
		"no watch":    func(d *Deps) { d.Watch = nil },
		"no sessions": func(d *Deps) { d.Sessions = nil },
		"no relays":   func(d *Deps) { d.Relays = nil },
	} {
		d := full()
		mutate(d)
		if d.RouteProblem() == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRevokingAnExpiredPendingCredentialNeverTouchesAnotherState(t *testing.T) {
	f := newSpawn(t)
	for _, state := range []string{"pending", "active", "revoked", "consumed"} {
		id := "spawn-" + state
		f.exec("INSERT INTO child_credentials(spawn_id,token_hash,parent_bot_id,child_name,host,herdr_session,pane_id,state,created_at,expires_at) VALUES(?,?,?,'kid','local','test','p',?,?,?)",
			id, HashChildToken("t"), f.parent, state, db.Now(), db.IsoIn(-1))
		if err := f.deps.exec(f.ctx, sqlRevokePending, id); err != nil {
			t.Fatal(err)
		}
		want := state
		if state == "pending" {
			want = "revoked"
		}
		if got := *f.str("SELECT state FROM child_credentials WHERE spawn_id=?", id); got != want {
			t.Errorf("%s became %s, want %s", state, got, want)
		}
	}
}

func TestARestrictedShareBotCannotReportPanesOrAnnounce(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	f.exec("INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES('w1','restricted','/tmp/cage',?)", db.Now())
	sup := &fakeSupport{}
	f.deps.Support = sup
	h := http.Header{}
	h.Set("X-AM-Bot-Token", "tok-w1")
	want := `{"error":"forbidden","reason":"restricted_bot"}`
	if r := f.deps.RelayPane(f.ctx, h, RelayPane{BotID: "w1", PaneID: "w1-9", Purpose: "x"}); r.Status != 403 || body(t, r) != want {
		t.Fatalf("pane: %d %s", r.Status, body(t, r))
	}
	if r := f.announce("w2", "caged"); r.Status != 403 || body(t, r) != want {
		t.Fatalf("announce: %d %s", r.Status, body(t, r))
	}
	if len(sup.notes) != 0 || sup.immediate != 0 || f.hooks.n() != 0 || len(f.watch.resolved) != 0 || f.claimed("relay-run-w2", "caged") {
		t.Fatal("a restricted bot reached a port")
	}
	f.exec("UPDATE shared_bots SET profile='trusted' WHERE bot_id='w1'")
	if r := f.deps.RelayPane(f.ctx, h, RelayPane{BotID: "w1", PaneID: "w1-9", Purpose: "x"}); r.Status != 200 {
		t.Fatalf("a trusted share bot reports panes: %d %s", r.Status, body(t, r))
	}
}

type replayWatch struct{ AnnounceWatch }

func (replayWatch) PortMode() ports.Mode { return ports.ModeReplay }

type liveWatch struct{ AnnounceWatch }

func (liveWatch) PortMode() ports.Mode { return ports.ModeLive }

type liveSessions struct{ fakeSessions }

func (liveSessions) PortMode() ports.Mode { return ports.ModeLive }

type liveHosts struct{ SpawnHosts }

func (liveHosts) PortMode() ports.Mode { return ports.ModeLive }

type liveSupport struct{ SpawnSupport }

func (liveSupport) PortMode() ports.Mode { return ports.ModeLive }

type replaySessions struct{ fakeSessions }

func (replaySessions) PortMode() ports.Mode { return ports.ModeReplay }

type replayHosts struct{ SpawnHosts }

func (replayHosts) PortMode() ports.Mode { return ports.ModeReplay }

type replaySupport struct{ SpawnSupport }

func (replaySupport) PortMode() ports.Mode { return ports.ModeReplay }

func TestRelayTargetSQLIsVerbatim(t *testing.T) {
	want := "SELECT r.id FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id\n         WHERE r.state='running' AND b.deleted_at IS NULL AND p.handed_off_to IS NULL AND p.host=?\n           AND COALESCE(r.herdr_session,?)=? AND (b.id=? OR r.pane_id=?) LIMIT 2"
	if sqlRelayTarget != want {
		t.Fatalf("drifted from api.rs relay_target_run:\n%s", sqlRelayTarget)
	}
}

func TestAnnounceCarriesTheShimAckAndReplyToIntoTheRoleQueue(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	f.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,pane_id) VALUES('rresp','resp','running','idle',?,'resp')", db.Now())
	for i, c := range []struct {
		ack, reply *string
		want       string
	}{
		{ptr(" true "), ptr(" r-1 "), `1|r-1|herdr_shim`},
		{ptr("1"), nil, `1||herdr_shim`},
		{ptr(" 1 "), nil, `1||herdr_shim`},
		{ptr("\t1\n"), nil, `1||herdr_shim`},
		{ptr("yes"), nil, `0||herdr_shim`},
		{nil, nil, `0||herdr_shim`},
	} {
		text := "ack case " + string(rune('a'+i))
		d := "ack-" + text
		r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:resp", DeliveryID: &d, Text: text, Ack: c.ack, ReplyTo: c.reply})
		if r.Status != http.StatusOK || r.Body["routed"] != "responder" {
			t.Fatalf("%d %s", r.Status, body(t, r))
		}
		got := f.str("SELECT json_extract(payload_json,'$.ack') || '|' || COALESCE(json_extract(payload_json,'$.reply_to'),'') || '|' || json_extract(payload_json,'$.via') FROM supervisor_inbox WHERE kind='bot_request' AND json_extract(payload_json,'$.text')=?", text)
		if got == nil || *got != c.want {
			t.Errorf("case %d: got %v, want %s", i, got, c.want)
		}
	}
}

type otherRunWatch struct {
	AnnounceWatch
	run *db.Run
}

func (w otherRunWatch) Resolve(context.Context, string, string) (*db.Run, error) { return w.run, nil }

func TestAWatchThatResolvesAnotherBotsRunIsARecipientMismatch(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	f.exec("INSERT INTO runs(id,bot_id,state,agent_status,started_at,pane_id) VALUES('rp','patrol','running','idle',?,'pp')", db.Now())
	other, err := f.deps.activeRun(f.ctx, "patrol")
	if err != nil || other == nil {
		t.Fatal(err)
	}
	f.deps.Watch = otherRunWatch{f.watch, other}
	r := f.announce("w2", "to w2")
	if r.Status != http.StatusBadRequest || body(t, r) != `{"error":"relay_recipient_mismatch"}` {
		t.Fatalf("%d %s", r.Status, body(t, r))
	}
	if f.claimed("rp", "to w2") || f.claimed("relay-run-w2", "to w2") {
		t.Fatal("a mismatched run was announced")
	}
}

func TestRelayTargetFollowsTheSendersOwnHerdrSession(t *testing.T) {
	f := newAnnounce(t)
	f.plainProject()
	f.bot("sender", "sender")
	f.bot("target", "target")
	sr := f.fakeRun("sender")
	tr := f.fakeRun("target")
	f.exec("UPDATE runs SET herdr_session='side' WHERE id IN (?,?)", sr, tr)
	r, err := f.deps.relayTargetRun(f.ctx, "sender", "bot:target")
	if err != nil || r == nil || r.ID != tr {
		t.Fatalf("a target in the sender's own session must resolve: %+v %v", r, err)
	}
	f.exec("UPDATE runs SET herdr_session='' WHERE id=?", sr)
	if r, _ := f.deps.relayTargetRun(f.ctx, "sender", "bot:target"); r != nil {
		t.Fatalf("an empty sender session is used as-is, not replaced by the host default: %+v", r)
	}
}

func TestAnEmptyHookTokenNeverMatchesAMissingTokenHeader(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	f.exec("INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES ('blank','p','blank','claude','cc0','',?)", db.Now())
	f.fakeRun("w2")
	f.deps.Support = &fakeSupport{}
	for _, h := range []http.Header{{}, {"X-Am-Bot-Token": {""}}} {
		if r := f.deps.RelayAnnounce(f.ctx, h, RelayAnnounce{BotID: "blank", ToAgent: "bot:w2", Text: "x"}); r.Status != 401 || body(t, r) != `{"error":"unknown bot or bad token"}` {
			t.Fatalf("announce %v: %d %s", h, r.Status, body(t, r))
		}
		if r := f.deps.RelayPane(f.ctx, h, RelayPane{BotID: "blank", PaneID: "p1"}); r.Status != 401 || body(t, r) != `{"error":"unknown bot or bad token"}` {
			t.Fatalf("pane %v: %d %s", h, r.Status, body(t, r))
		}
	}
}

func TestAHostWithoutASessionLeavesTheTargetUnverified(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	f.fakeRun("w2")
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", Text: "x"}); r.Status != 200 || body(t, r) != `{}` {
		t.Fatalf("with a session the target is found: %d %s", r.Status, body(t, r))
	}
	f.deps.Sessions = fakeSessions{m: map[string]string{}}
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", Text: "x"}); r.Status != 403 || body(t, r) != `{"error":"relay_target_unverified","message":"無法確認目標 bot，請使用 bot ID"}` {
		t.Fatalf("no session for the host: %d %s", r.Status, body(t, r))
	}
}

type handoffWatch struct {
	AnnounceWatch
	notes *[]string
}

func (handoffWatch) Resolve(context.Context, string, string) (*db.Run, error) { return nil, nil }
func (w handoffWatch) NoteHandoffDirect(_ context.Context, from, to string) {
	*w.notes = append(*w.notes, from+"|"+to)
}

func TestAnUnresolvedAnnounceNotesTheHandoffDirect(t *testing.T) {
	f := newAnnounce(t)
	f.flow()
	run := f.fakeRun("w2")
	var notes []string
	f.deps.Watch = handoffWatch{f.watch, &notes}
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", DeliveryID: ptr("d-h"), Text: "handoff"}); r.Status != 200 || body(t, r) != `{}` {
		t.Fatalf("%d %s", r.Status, body(t, r))
	}
	if len(notes) != 1 || notes[0] != "w1|"+run {
		t.Fatalf("note_handoff_direct: %v", notes)
	}
	if r := f.send("tok-w1", RelayAnnounce{BotID: "w1", ToAgent: "bot:w2", DeliveryID: ptr("d-h2"), Text: "  "}); r.Status != 200 || len(notes) != 1 {
		t.Fatalf("blank text skips resolve and the note: %d %v", r.Status, notes)
	}
}
