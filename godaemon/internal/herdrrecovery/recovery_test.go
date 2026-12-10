package herdrrecovery

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const session = "am"

var fence = ports.HostFence{HostID: LocalHost, Generation: 1}

type fakeClock struct {
	*portstest.FakeClock
	slept   []time.Duration
	onSleep func()
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	c.Advance(d)
	if c.onSleep != nil {
		c.onSleep()
	}
	return ctx.Err()
}

type fakeMaintenance struct {
	upgrading string
	active    bool
	err       error
}

func (m *fakeMaintenance) HerdrUpgradeRunning(host string) bool { return m.upgrading == host }
func (m *fakeMaintenance) HerdrMaintenanceActive(context.Context) (bool, error) {
	return m.active, m.err
}

type fakeLock struct {
	mu     sync.Mutex
	held   bool
	hosts  []string
	unlock int
	err    error
}

func (l *fakeLock) LockHostPass(ctx context.Context, host string) (context.Context, func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return nil, nil, l.err
	}
	l.hosts = append(l.hosts, host)
	l.held = true
	return ctx, func() {
		l.mu.Lock()
		l.held = false
		l.unlock++
		l.mu.Unlock()
	}, nil
}

type fakeRestarter struct {
	bots     []string
	before   func(bot string)
	fail     map[string]error
	lockHeld func() bool
	unlocked bool
}

func (r *fakeRestarter) RestartBotResumeNative(_ context.Context, bot ports.BotID) (ports.RunID, error) {
	r.bots = append(r.bots, bot)
	if r.before != nil {
		r.before(bot)
	}
	if r.lockHeld != nil && !r.lockHeld() {
		r.unlocked = true
	}
	if err := r.fail[bot]; err != nil {
		return "", err
	}
	return "new-" + bot, nil
}

type fixture struct {
	t       *testing.T
	ctx     context.Context
	store   *db.CoreStore
	raw     *sql.DB
	herdr   *portstest.FakeHerdrPort
	auth    *portstest.FakeHostAuthority
	clock   *fakeClock
	maint   *fakeMaintenance
	lock    *fakeLock
	restart *fakeRestarter
	bus     *eventbus.Bus
	rx      *eventbus.Receiver[eventbus.WsEvent]
	s       *Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+shadowPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	f := &fixture{
		t:       t,
		ctx:     context.Background(),
		store:   store,
		raw:     raw,
		herdr:   portstest.NewFakeHerdrPort(portstest.NewCallLog()),
		auth:    portstest.NewFakeHostAuthority(portstest.NewCallLog()),
		clock:   &fakeClock{FakeClock: portstest.NewFakeClock(1791115200000)},
		maint:   &fakeMaintenance{},
		lock:    &fakeLock{},
		restart: &fakeRestarter{fail: map[string]error{}},
		bus:     eventbus.NewBus(),
	}
	f.restart.lockHeld = func() bool {
		f.lock.mu.Lock()
		defer f.lock.mu.Unlock()
		return f.lock.held
	}
	f.auth.SetLive(LocalHost, fence.Generation)
	f.rx = f.bus.Subscribe()
	t.Cleanup(f.rx.Close)
	f.s = New(Deps{Store: store, Herdr: f.herdr, Authority: f.auth, Maintenance: f.maint, PassLock: f.lock, Restarter: f.restart, Clock: f.clock, Events: f.bus})
	f.exec("INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','Demo Project','2026-10-04T00:00:00.000Z')")
	return f
}

func (f *fixture) exec(stmt string, args ...any) {
	f.t.Helper()
	if err := f.store.Write(f.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(f.ctx, stmt, args...)
		return err
	}); err != nil {
		f.t.Fatalf("%s: %v", stmt, err)
	}
}

func (f *fixture) bot(id string) {
	f.t.Helper()
	f.exec("INSERT INTO bots (id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES (?,'p',?,'codex','[]',0,1,'tok',?)", id, id, db.Now())
}

func (f *fixture) child(id, parent string) {
	f.t.Helper()
	f.exec("INSERT INTO bots (id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,managed_by,parent_bot_id,created_at) VALUES (?,'p',?,'claude','[]',0,1,'tok','child',?,?)", id, id, parent, db.Now())
}

func (f *fixture) run(bot string) string {
	f.t.Helper()
	id := "run-" + bot
	f.exec("INSERT INTO runs (id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,started_at) VALUES (?,?,'running','idle','w1',?,?,?,?)", id, bot, "pane-"+bot, "agent-"+bot, session, db.Now())
	return id
}

func (f *fixture) pane(bot string, agent *string) {
	f.herdr.SetPane(ports.HerdrPaneInfo{ID: "pane-" + bot, WorkspaceID: "w1", Agent: agent})
}

func (f *fixture) recover(guard *Guard) *Report {
	return f.s.Recover(f.ctx, fence, session, guard)
}

func (f *fixture) events() map[string][]string {
	f.t.Helper()
	out := map[string][]string{}
	for {
		ev, _, err := f.rx.Poll()
		if err != nil {
			return out
		}
		out[ev.Kind] = append(out[ev.Kind], string(ev.Data()))
	}
}

type alert struct{ key, payload string }

func (f *fixture) alerts() []alert {
	f.t.Helper()
	var out []alert
	if err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(f.ctx, "SELECT event_key, payload_json FROM supervisor_inbox WHERE kind='ops_alert'")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a alert
			if err := rows.Scan(&a.key, &a.payload); err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	}); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func str(s string) *string { return &s }

func TestRecoveryBackoffIsBoundedAndResetsAfterTheWindow(t *testing.T) {
	start := ports.MonoTime(time.Hour)
	at := func(d time.Duration) ports.MonoTime { return start + ports.MonoTime(d) }
	var guard Guard
	want := func(now ports.MonoTime, delay time.Duration, ok bool) {
		t.Helper()
		if got, gotOK := guard.delay(now); got != delay || gotOK != ok {
			t.Fatalf("delay(%v) = %v %v, want %v %v", now, got, gotOK, delay, ok)
		}
	}
	want(start, Backoff[0], true)
	guard.record(start)
	want(at(time.Second), Backoff[1], true)
	guard.record(at(time.Second))
	want(at(2*time.Second), Backoff[2], true)
	guard.record(at(2 * time.Second))
	want(at(3*time.Second), 0, false)
	want(at(AttemptWindow+2*time.Second), Backoff[0], true)
}

func TestFullPaneLossResumesOnlyTheParentAndNotifiesTheBrowserAndAGM(t *testing.T) {
	f := newFixture(t)
	f.bot("top-level")
	f.run("top-level")
	f.child("top-level-worker", "top-level")
	f.run("top-level-worker")

	var guard Guard
	report := f.recover(&guard)
	if report == nil {
		t.Fatal("confirmed full pane loss")
	}
	if len(report.Resumed) != 1 || report.Resumed[0].BotID != "top-level" || report.Resumed[0].Name != "top-level" || report.Resumed[0].RunID != "new-top-level" {
		t.Fatalf("resumed = %+v", report.Resumed)
	}
	if len(report.Failed) != 0 {
		t.Fatalf("failed = %+v", report.Failed)
	}
	if len(report.ChildrenLost) != 1 || report.ChildrenLost[0].BotID != "top-level-worker" {
		t.Fatalf("children lost = %+v", report.ChildrenLost)
	}
	if len(f.restart.bots) != 1 || f.restart.bots[0] != "top-level" {
		t.Fatalf("child agent is never started independently: %v", f.restart.bots)
	}
	if f.restart.unlocked || f.lock.unlock != 1 || len(f.lock.hosts) != 1 || f.lock.hosts[0] != LocalHost {
		t.Fatalf("the local host pass lock is held across the restart and released once: %+v", f.lock)
	}
	if len(f.clock.slept) != 1 || f.clock.slept[0] != Backoff[0] {
		t.Fatalf("first attempt waits the first backoff: %v", f.clock.slept)
	}

	f.s.Publish(f.ctx, *report)
	alerts := f.alerts()
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v", alerts)
	}
	if !strings.Contains(alerts[0].key, report.RecoveryID) || alerts[0].key != "ops_alert:daemon:herdr_unexpected_restart:"+report.RecoveryID {
		t.Fatalf("event key = %s", alerts[0].key)
	}
	decoded, err := serdejson.DecodeAny(alerts[0].payload)
	if err != nil {
		t.Fatal(err)
	}
	payload := decoded.(map[string]any)
	if payload["reason"] != "herdr_unexpected_restart" || payload["source"] != "daemon" || payload["subject"] != "local herdr" {
		t.Fatalf("payload = %s", alerts[0].payload)
	}
	wantPayload := `{"action":"請檢查 herdr 與 bot 狀態；遺失的 child pane 不會由 daemon 重建。","children_lost_count":1,"detail":"herdr 本機非預期重啟：頂層 bot 接回 1 顆（top-level），失敗 0 顆（無），遺失 child pane 1 個（top-level-worker）。","failed_count":0,"limited":false,"reason":"herdr_unexpected_restart","recovery_id":"` + report.RecoveryID + `","resumed_count":1,"skipped":null,"source":"daemon","subject":"local herdr"}`
	if alerts[0].payload != wantPayload {
		t.Fatalf("payload drifted\n got %s\nwant %s", alerts[0].payload, wantPayload)
	}
	if !strings.Contains(payload["detail"].(string), "top-level") {
		t.Fatalf("detail = %v", payload["detail"])
	}

	events := f.events()
	wantDone := `{"children_lost":[{"bot_id":"top-level-worker","name":"top-level-worker","parent_bot_id":"top-level"}],"failed":[],"limited":false,"recovery_id":"` + report.RecoveryID + `","resumed":[{"bot_id":"top-level","name":"top-level","run_id":"new-top-level"}],"skipped":null}`
	if got := events[KindRecoveryDone]; len(got) != 1 || got[0] != wantDone {
		t.Fatalf("browser event must carry the recovery report\n got %v\nwant %s", got, wantDone)
	}
	if got := events[KindSupervisorChanged]; len(got) != 1 || got[0] != `{"ops_alert":"`+alerts[0].key+`"}` {
		t.Fatalf("AGM inbox insert invalidates the open AGM panel: %v", got)
	}

	f.s.Publish(f.ctx, *report)
	events = f.events()
	if len(f.alerts()) != 1 || len(events[KindSupervisorChanged]) != 0 || len(events[KindRecoveryDone]) != 1 {
		t.Fatalf("a repeated report queues no second alert: %v", events)
	}
}

func TestARestartedHerdrWithRestoredEmptyPanesResumes(t *testing.T) {
	f := newFixture(t)
	f.bot("top-level")
	f.run("top-level")
	f.pane("top-level", str("codex"))

	var plan Affected
	if err := f.store.Read(func(q db.CoreConn) (err error) {
		plan, err = AffectedOn(f.ctx, q, LocalHost)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.s.allRunPanesAreUnoccupied(f.ctx, fence, session, plan); err != nil || ok {
		t.Fatalf("a pane that still hosts an agent is not restart evidence: %v %v", ok, err)
	}
	var guard Guard
	if report := f.recover(&guard); report != nil || len(f.restart.bots) != 0 {
		t.Fatalf("an occupied pane must not be recovered: %+v", report)
	}

	f.pane("top-level", nil)
	panes, err := f.herdr.PaneList(f.ctx, fence, session, "")
	if err != nil || len(panes) != 1 || panes[0].ID != "pane-top-level" || panes[0].Agent != nil {
		t.Fatalf("the restored pane is an empty shell: %+v %v", panes, err)
	}
	report := f.recover(&guard)
	if report == nil {
		t.Fatal("restored empty pane ids prove the agent processes were lost")
	}
	if len(report.Resumed) != 1 || report.Resumed[0].BotID != "top-level" || len(report.Failed) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if len(f.restart.bots) != 1 || f.restart.bots[0] != "top-level" {
		t.Fatalf("the original native session is resumed once: %v", f.restart.bots)
	}
	for _, call := range f.herdr.CallsSnapshot() {
		if call.Method != "pane.list" || call.Fence != fence || call.Session != session {
			t.Fatalf("only the reconnected session's pane list is read: %+v", call)
		}
	}
}

func TestMaintenanceOwnsTheReconnect(t *testing.T) {
	for name, set := range map[string]func(*fakeMaintenance){
		"upgrade":    func(m *fakeMaintenance) { m.upgrading = LocalHost },
		"window":     func(m *fakeMaintenance) { m.active = true },
		"unreadable": func(m *fakeMaintenance) { m.err = errors.New("db down") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.bot("top")
			f.run("top")
			set(f.maint)
			var guard Guard
			if report := f.recover(&guard); report != nil || len(f.lock.hosts) != 0 || len(f.restart.bots) != 0 {
				t.Fatalf("maintenance owns it: %+v", report)
			}
		})
	}
	f := newFixture(t)
	f.bot("top")
	f.run("top")
	f.maint.upgrading = "remote1"
	var guard Guard
	if report := f.recover(&guard); report == nil || len(report.Resumed) != 1 {
		t.Fatalf("another host's upgrade does not own the local reconnect: %+v", report)
	}
}

func TestNoEvidenceOfAFullRestartReturnsNothing(t *testing.T) {
	f := newFixture(t)
	var guard Guard
	if report := f.recover(&guard); report != nil {
		t.Fatalf("no active runs: %+v", report)
	}
	f.bot("top")
	f.run("top")
	f.exec("UPDATE runs SET pane_id = '' WHERE bot_id = 'top'")
	if report := f.recover(&guard); report != nil {
		t.Fatalf("a run without a known pane is not evidence: %+v", report)
	}
	f.exec("UPDATE runs SET pane_id = 'pane-top' WHERE bot_id = 'top'")
	f.herdr.SetErr(errors.New("socket closed"))
	if report := f.recover(&guard); report != nil {
		t.Fatalf("an unreadable pane list is not evidence: %+v", report)
	}
	f.herdr.SetErr(nil)
	f.lock.err = errors.New("shutting down")
	if report := f.recover(&guard); report != nil {
		t.Fatalf("no pass lock, no recovery: %+v", report)
	}
	f.lock.err = nil
	if _, err := f.raw.Exec("ALTER TABLE runs RENAME TO gone_runs"); err != nil {
		t.Fatal(err)
	}
	if report := f.recover(&guard); report != nil {
		t.Fatalf("unreadable runs: %+v", report)
	}
	if len(f.restart.bots) != 0 || len(f.clock.slept) != 0 || len(guard.attempts) != 0 {
		t.Fatalf("nothing was attempted: %v %v", f.restart.bots, f.clock.slept)
	}
}

func TestOnlyChildrenLostReportsWithoutAnAttempt(t *testing.T) {
	f := newFixture(t)
	f.bot("top")
	f.child("top-worker", "top")
	f.run("top-worker")
	var guard Guard
	report := f.recover(&guard)
	if report == nil || len(report.ChildrenLost) != 1 || len(report.Resumed) != 0 || report.Limited || report.Skipped != nil || report.RecoveryID == "" {
		t.Fatalf("report = %+v", report)
	}
	if len(f.clock.slept) != 0 || len(guard.attempts) != 0 || len(f.restart.bots) != 0 {
		t.Fatal("no top-level run means no backoff and no attempt")
	}
	if got := Detail(*report); got != "herdr 本機非預期重啟：頂層 bot 接回 0 顆（無），失敗 0 顆（無），遺失 child pane 1 個（top-worker）。" {
		t.Fatalf("detail = %s", got)
	}
}

func TestTheCircuitOpensAfterThreeAttempts(t *testing.T) {
	f := newFixture(t)
	f.bot("top")
	f.run("top")
	var guard Guard
	for i := range MaxAttempts {
		report := f.recover(&guard)
		if report == nil || report.Limited || len(report.Resumed) != 1 {
			t.Fatalf("attempt %d: %+v", i, report)
		}
	}
	if len(f.clock.slept) != MaxAttempts || f.clock.slept[0] != Backoff[0] || f.clock.slept[1] != Backoff[1] || f.clock.slept[2] != Backoff[2] {
		t.Fatalf("backoff = %v", f.clock.slept)
	}
	report := f.recover(&guard)
	if report == nil || !report.Limited || len(report.Resumed) != 0 || len(f.restart.bots) != MaxAttempts || len(f.clock.slept) != MaxAttempts {
		t.Fatalf("the fuse is open and no bot was started: %+v", report)
	}
	if got := Detail(*report); !strings.HasSuffix(got, "已達自動接回上限。") {
		t.Fatalf("detail = %s", got)
	}
	f.clock.Advance(AttemptWindow)
	if report := f.recover(&guard); report == nil || report.Limited || len(report.Resumed) != 1 {
		t.Fatalf("the window resets the fuse: %+v", report)
	}
}

func TestChangesDuringTheBackoffSkipTheAttempt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		during func(*fixture)
		want   string
	}{
		{"maintenance", func(f *fixture) { f.maint.active = true }, SkipMaintenanceStarted},
		{"runs gone", func(f *fixture) { f.exec("UPDATE runs SET state='exited' WHERE bot_id='top'") }, SkipNoTopLevelRuns},
		{"pane reused", func(f *fixture) { f.pane("top", str("claude")) }, SkipPanesStillHosted},
		{"pane list fails", func(f *fixture) { f.herdr.SetErr(errors.New("socket closed")) }, "pane_list_failed:socket closed"},
		{"runs unreadable", func(f *fixture) {
			if _, err := f.raw.Exec("ALTER TABLE supervisors RENAME TO gone_supervisors"); err != nil {
				f.t.Fatal(err)
			}
		}, "active_runs_unavailable:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.bot("top")
			f.run("top")
			f.child("top-worker", "top")
			f.run("top-worker")
			f.clock.onSleep = func() { tc.during(f) }
			var guard Guard
			report := f.recover(&guard)
			if report == nil || report.Skipped == nil || !strings.HasPrefix(*report.Skipped, tc.want) {
				t.Fatalf("skipped = %+v", report)
			}
			if tc.name != "pane list fails" && tc.name != "runs unreadable" && *report.Skipped != tc.want {
				t.Fatalf("skipped = %s", *report.Skipped)
			}
			if len(f.restart.bots) != 0 || len(guard.attempts) != 0 || len(report.Resumed) != 0 {
				t.Fatal("a skipped attempt starts nothing and does not burn the fuse")
			}
			if got := Detail(*report); !strings.HasSuffix(got, "接回略過："+*report.Skipped+"。") {
				t.Fatalf("detail = %s", got)
			}
			if tc.name == "runs gone" && len(report.ChildrenLost) != 1 {
				t.Fatalf("children are re-read after the backoff: %+v", report.ChildrenLost)
			}
		})
	}
}

func TestAFailedRestartIsReportedAndTheRestContinue(t *testing.T) {
	f := newFixture(t)
	f.bot("a")
	f.run("a")
	f.bot("b")
	f.run("b")
	f.restart.fail["a"] = errors.New("Conflict(\"busy\")")
	var guard Guard
	report := f.recover(&guard)
	if report == nil || len(report.Failed) != 1 || report.Failed[0] != (Failed{BotID: "a", Name: "a", Error: "Conflict(\"busy\")"}) {
		t.Fatalf("failed = %+v", report)
	}
	if len(report.Resumed) != 1 || report.Resumed[0].BotID != "b" {
		t.Fatalf("resumed = %+v", report.Resumed)
	}
	want := "herdr 本機非預期重啟：頂層 bot 接回 1 顆（b），失敗 1 顆（a（Conflict(\"busy\")）），遺失 child pane 0 個（無）。"
	if got := Detail(*report); got != want {
		t.Fatalf("detail\n got %s\nwant %s", got, want)
	}
	if got := report.JSON()["failed"].([]any)[0].(map[string]any); got["error"] != "Conflict(\"busy\")" || got["bot_id"] != "a" || got["name"] != "a" {
		t.Fatalf("failed json = %v", got)
	}
}

func TestAffectedFollowsTheUpgradePlan(t *testing.T) {
	f := newFixture(t)
	f.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('rp','/r','remote','remote1','2026-10-04T00:00:00.000Z')")
	f.bot("sup")
	f.run("sup")
	f.bot("idle")
	f.run("idle")
	f.bot("working")
	f.run("working")
	f.exec("UPDATE runs SET agent_status='working' WHERE bot_id='working'")
	f.bot("blocked")
	f.run("blocked")
	f.exec("UPDATE runs SET agent_status='blocked' WHERE bot_id='blocked'")
	f.bot("inflight")
	f.run("inflight")
	f.exec("INSERT INTO conversations (id,bot_id,created_at) VALUES ('c1','inflight','t')")
	f.exec("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('t1','c1','run-inflight','web','in_flight','ok','t')")
	f.bot("deleted")
	f.run("deleted")
	f.exec("UPDATE bots SET deleted_at='t' WHERE id='deleted'")
	f.bot("default-run")
	f.run("default-run")
	f.exec("UPDATE runs SET herdr_session='default' WHERE bot_id='default-run'")
	f.bot("default-bot")
	f.run("default-bot")
	f.exec("UPDATE bots SET herdr_session='default' WHERE id='default-bot'")
	f.bot("remote")
	f.run("remote")
	f.exec("UPDATE bots SET project_id='rp' WHERE id='remote'")
	f.bot("stopped")
	f.run("stopped")
	f.exec("UPDATE runs SET state='exited' WHERE bot_id='stopped'")
	f.child("idle-kid", "idle")
	f.run("idle-kid")
	f.exec("UPDATE runs SET agent_title='fix the build' WHERE bot_id='idle-kid'")
	f.exec("UPDATE bots SET name='demo-project-abc123-kid' WHERE id='idle-kid'")
	f.bot("adopted")
	f.run("adopted")
	f.exec("UPDATE bots SET parent_bot_id='idle' WHERE id='adopted'")
	f.bot("blank-parent")
	f.run("blank-parent")
	f.exec("UPDATE bots SET parent_bot_id='' WHERE id='blank-parent'")
	f.exec("INSERT INTO supervisors (id,bot_id,created_at,updated_at) VALUES ('main','sup','t','t')")

	read := func(host string) Affected {
		var plan Affected
		if err := f.store.Read(func(q db.CoreConn) (err error) {
			plan, err = AffectedOn(f.ctx, q, host)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	plan := read(LocalHost)
	var resume []string
	for _, r := range plan.Resume {
		if r.Name != r.BotID {
			t.Fatalf("resumable keeps the bot name: %+v", r)
		}
		resume = append(resume, r.BotID)
	}
	if resume[len(resume)-1] != "sup" {
		t.Fatalf("the supervisor is resumed last: %v", resume)
	}
	slices.Sort(resume)
	if got := strings.Join(resume, ","); got != "blank-parent,blocked,idle,inflight,sup,working" {
		t.Fatalf("resume = %s", got)
	}
	slices.Sort(plan.Busy)
	if got := strings.Join(plan.Busy, "|"); got != "blocked (blocked)|inflight (turn_in_flight)|working (working)" {
		t.Fatalf("busy = %s", got)
	}
	if len(plan.Children) != 2 {
		t.Fatalf("children = %+v", plan.Children)
	}
	slices.SortFunc(plan.Children, func(a, b LostChild) int { return -strings.Compare(a.BotID, b.BotID) })
	kid, adopted := plan.Children[0], plan.Children[1]
	if kid.BotID != "idle-kid" || kid.Name != "kid" || kid.ParentBotID == nil || *kid.ParentBotID != "idle" || kid.Title == nil || *kid.Title != "fix the build" {
		t.Fatalf("spawned child = %+v", kid)
	}
	if adopted.BotID != "adopted" || adopted.Name != "adopted" || adopted.ParentBotID == nil || *adopted.ParentBotID != "idle" || adopted.Title != nil {
		t.Fatalf("a parented bot that is not managed as a child keeps its own name: %+v", adopted)
	}
	if remote := read("remote1"); len(remote.Resume) != 1 || remote.Resume[0].BotID != "remote" || len(remote.Children) != 0 {
		t.Fatalf("remote plan = %+v", remote)
	}
	f.exec("UPDATE supervisors SET bot_id='' WHERE id='main'")
	var first []string
	for range 2 {
		var ids []string
		for _, r := range read(LocalHost).Resume {
			ids = append(ids, r.BotID)
		}
		if first == nil {
			first = ids
		} else if !slices.Equal(first, ids) || len(ids) != 6 {
			t.Fatalf("an empty supervisor bot id reorders nothing: %v vs %v", first, ids)
		}
	}
}

func TestSQLAndTextAreVerbatim(t *testing.T) {
	upgrade := read(t, "../../../daemon/src/herdr_upgrade.rs")
	for _, lit := range []string{
		`"` + sqlSupervisorBot + `"`,
		`if bot.deleted_at.is_some() || crate::db::bot_host(app.db(), &bot.id).await? != host {`,
		`if crate::app_ports_p12::in_default_session(&run) || bot.herdr_session.as_deref() == Some("default") {`,
		`if bot.managed_by == "child" || parent.is_some() {`,
		`crate::config::short_child_name(&project_label, &bot.name)`,
		`Some("turn_in_flight")`,
		`out.busy.push(format!("{} ({why})", bot.name));`,
		`crate::bulk_restart::supervisor_last(pairs, supervisor.as_deref())`,
	} {
		if !strings.Contains(upgrade, lit) {
			t.Errorf("herdr_upgrade.rs drifted: %s", lit)
		}
	}
	base := read(t, "../../../crates/am-base/src/db.rs")
	for _, lit := range []string{
		`"SELECT * FROM runs WHERE state IN ('starting','running','stopping')"`,
		`"SELECT * FROM bots WHERE id = ?"`,
		`"SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?"`,
	} {
		if !strings.Contains(base, lit) {
			t.Errorf("db.rs drifted: %s", lit)
		}
	}
	src := read(t, "../../../daemon/src/herdr_recovery.rs")
	rustFormat := strings.NewReplacer("%d", "{}", "%s", "{}").Replace(detailFormat)
	for _, lit := range []string{
		`const ATTEMPT_WINDOW: Duration = Duration::from_secs(30 * 60);`,
		`const MAX_ATTEMPTS: usize = 3;`,
		`Duration::from_secs(2),
    Duration::from_secs(10),
    Duration::from_secs(30),`,
		`app.emit("` + KindRecoveryDone + `", data).await;`,
		`"` + KindSupervisorChanged + `",
                serde_json::json!({"ops_alert": event_key}),`,
		`"` + rustFormat + `",`,
		`.map(|bot| format!("{}（{}）", bot.name, bot.error))`,
		`"` + noneLabel + `".to_string()`,
		`names.join("` + nameJoiner + `")`,
		`if report.limited { "` + limitedNote + `" } else { "" },`,
		`format!("接回略過：{reason}。")`,
		`"` + alertKeyHead + `{}",`,
		`"` + alertReason + `",
        "` + alertSubject + `",`,
		`"recovery_id": report.recovery_id,
            "resumed_count": report.resumed.len(),
            "failed_count": report.failed.len(),
            "children_lost_count": report.children_lost.len(),
            "limited": report.limited,
            "skipped": report.skipped,`,
		`"` + alertAction + `",`,
		`Some("` + SkipMaintenanceStarted + `".into())`,
		`Some("` + SkipNoTopLevelRuns + `".into())`,
		`Some("` + SkipPanesStillHosted + `".into())`,
		`format!("` + skipRunsUnavailable + `{error}")`,
		`format!("` + skipPaneListFailed + `{error}")`,
		`let pass_lock = crate::reconcile::host_pass_lock(app.as_ref(), crate::config::LOCAL_HOST).await;`,
		`if crate::herdr_upgrade::is_running(app, crate::config::LOCAL_HOST) {`,
		`match crate::runners::herdr_maintenance::active(app).await {`,
		`crate::app_ports_p12::restart_bot_resume_native(app, &bot.bot_id).await`,
		`let panes = client.pane_list(None).await?;`,
		`.is_some_and(|pane| pane.agent.is_some())`,
		`pub recovery_id: String,
    pub resumed: Vec<Resumed>,
    pub failed: Vec<Failed>,
    pub children_lost: Vec<crate::herdr_upgrade::LostChild>,
    pub limited: bool,
    pub skipped: Option<String>,`,
	} {
		if !strings.Contains(src, lit) {
			t.Errorf("herdr_recovery.rs drifted: %s", lit)
		}
	}
	if fmtSkipped := strings.Replace(skippedNote, "%s", "{reason}", 1); fmtSkipped != "接回略過：{reason}。" {
		t.Errorf("skipped note drifted: %s", fmtSkipped)
	}
	if rustFailed := strings.ReplaceAll(failedFormat, "%s", "{}"); rustFailed != "{}（{}）" {
		t.Errorf("failed format drifted: %s", rustFailed)
	}
	for _, lit := range []string{
		`pub struct Resumable {
    pub bot_id: String,
    pub name: String,
}`,
		`pub struct LostChild {
    pub bot_id: String,
    pub name: String,
    pub parent_bot_id: Option<String>,`,
		`#[serde(skip)]
    pub title: Option<String>,`,
	} {
		if !strings.Contains(upgrade, lit) {
			t.Errorf("herdr_upgrade.rs drifted: %s", lit)
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
