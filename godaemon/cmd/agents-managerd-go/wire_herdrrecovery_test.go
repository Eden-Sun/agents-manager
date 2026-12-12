package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrrecovery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

type recoveryClock struct {
	*portstest.FakeClock
	mu    sync.Mutex
	slept []time.Duration
}

func (c *recoveryClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.slept = append(c.slept, d)
	c.mu.Unlock()
	c.Advance(d)
	return ctx.Err()
}

type recoveryLock struct {
	mu    sync.Mutex
	hosts []string
}

func (l *recoveryLock) LockHostPass(ctx context.Context, host string) (context.Context, func(), error) {
	l.mu.Lock()
	l.hosts = append(l.hosts, host)
	l.mu.Unlock()
	return ctx, func() {}, nil
}

func (l *recoveryLock) taken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.hosts)
}

type recoveryRestarter struct {
	mu   sync.Mutex
	bots []ports.BotID
}

func (r *recoveryRestarter) RestartBotResumeNative(_ context.Context, bot ports.BotID) (ports.RunID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bots = append(r.bots, bot)
	return "new-" + bot, nil
}

func (r *recoveryRestarter) restarted() []ports.BotID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.bots)
}

type recoveryMaintenance struct {
	upgrading string
	asked     int
}

func (m *recoveryMaintenance) HerdrUpgradeRunning(host string) bool {
	m.asked++
	return m.upgrading == host
}

func (m *recoveryMaintenance) HerdrMaintenanceActive(context.Context) (bool, error) {
	return false, nil
}

type recoveryFixture struct {
	c       *core
	auth    *portstest.FakeHostAuthority
	authLog *portstest.CallLog
	herdr   *portstest.FakeHerdrPort
	clock   *recoveryClock
	lock    *recoveryLock
	restart *recoveryRestarter
	maint   *recoveryMaintenance
}

func newRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	f := &recoveryFixture{
		c:       c,
		authLog: portstest.NewCallLog(),
		herdr:   portstest.NewFakeHerdrPort(portstest.NewCallLog()),
		clock:   &recoveryClock{FakeClock: portstest.NewFakeClock(1791115200000)},
		lock:    &recoveryLock{},
		restart: &recoveryRestarter{},
		maint:   &recoveryMaintenance{},
	}
	f.auth = portstest.NewFakeHostAuthority(f.authLog)
	f.auth.SetLive(herdrrecovery.LocalHost, 1)
	c.rt.HerdrPort = f.herdr
	c.rt.Clock = f.clock
	c.events.recovery = recoveryInputs{Authority: f.auth, PassLock: f.lock, Restarter: f.restart, Maintenance: f.maint}
	return f
}

func (f *recoveryFixture) seedTopLevelRun(t *testing.T) {
	t.Helper()
	ctx := testCtx(t)
	err := f.c.store.Write(ctx, func(q db.CoreConn) error {
		for _, stmt := range []string{
			"INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/p','p','local','2026-10-04T00:00:00.000Z')",
			"INSERT INTO bots(id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES('b1','p1','b1','claude','[]',0,1,'tok','2026-10-04T00:00:00.000Z')",
			"INSERT INTO runs(id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,agent_status_since,started_at) VALUES('r1','b1','running','idle','w1','p1','agent','am','2026-10-04T11:00:00.000Z','2026-10-04T10:00:00.000Z')",
		} {
			if _, err := q.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *recoveryFixture) fenceReads() int {
	n := 0
	for _, e := range f.authLog.Snapshot() {
		if e.Method == "fence" {
			n++
		}
	}
	return n
}

func (f *recoveryFixture) paneListSessions() []ports.SessionID {
	var out []ports.SessionID
	for _, call := range f.herdr.CallsSnapshot() {
		if call.Method == "pane.list" {
			out = append(out, call.Session)
		}
	}
	return out
}

func (f *recoveryFixture) emitted(t *testing.T, kind string) []map[string]any {
	t.Helper()
	backlog, _ := f.c.bus.Backlog(0)
	var out []map[string]any
	for _, ev := range backlog {
		if ev.Kind != kind {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(ev.Data(), &payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, payload)
	}
	return out
}

func (f *recoveryFixture) opsAlerts(t *testing.T) []string {
	t.Helper()
	var keys []string
	err := f.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(testCtx(t), "SELECT event_key FROM supervisor_inbox WHERE kind='ops_alert'")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			keys = append(keys, k)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestAReestablishedMainStreamRunsTheRecovery(t *testing.T) {
	f := newRecoveryFixture(t)
	seedRunningBot(t, f.c)
	wireEveryEventInput(t, f.c)
	f.c.events.recovery = recoveryInputs{Authority: f.auth, PassLock: f.lock, Restarter: nil, Maintenance: f.maint}
	global := f.c.events.runtime.global
	global.Established(testCtx(t), "local", "am", events.Role{Main: true}, false)
	if got := f.restart.restarted(); len(got) != 0 {
		t.Fatalf("a first connection is not a reconnect: %v", got)
	}
	global.Established(testCtx(t), "local", "am", events.Role{Main: true}, true)
	if got := f.restart.restarted(); len(got) != 0 {
		t.Fatalf("recovery without a restarter must not dispatch: %v", got)
	}
	f.c.events.recovery.Restarter = f.restart
	global.Established(testCtx(t), "local", "am", events.Role{Main: true}, true)
	if got := f.restart.restarted(); !slices.Equal(got, []ports.BotID{"b1"}) {
		t.Fatalf("the reconnect of the main stream must resume the top-level bot: %v", got)
	}
}

func TestAFullRestartResumesTheTopLevelBotAndPublishesTheReport(t *testing.T) {
	f := newRecoveryFixture(t)
	f.seedTopLevelRun(t)
	f.c.events.reconnect.Recover(testCtx(t), "local", "am")
	if got := f.restart.restarted(); !slices.Equal(got, []ports.BotID{"b1"}) {
		t.Fatalf("restarted = %v", got)
	}
	if got := f.lock.taken(); !slices.Equal(got, []string{"local"}) {
		t.Fatalf("host pass locks = %v", got)
	}
	if got := f.paneListSessions(); len(got) == 0 || slices.ContainsFunc(got, func(s ports.SessionID) bool { return s != "am" }) {
		t.Fatalf("the panes must be listed in the reconnected session, got %v", got)
	}
	done := f.emitted(t, herdrrecovery.KindRecoveryDone)
	if len(done) != 1 {
		t.Fatalf("herdr_recovery_done = %v", done)
	}
	resumed, _ := done[0]["resumed"].([]any)
	if len(resumed) != 1 || resumed[0].(map[string]any)["run_id"] != "new-b1" {
		t.Fatalf("report = %v", done[0])
	}
	alerts := f.opsAlerts(t)
	if len(alerts) != 1 || !strings.HasPrefix(alerts[0], "ops_alert:daemon:herdr_unexpected_restart:") || !strings.HasSuffix(alerts[0], done[0]["recovery_id"].(string)) {
		t.Fatalf("ops_alert keys = %v", alerts)
	}
	if got := f.emitted(t, herdrrecovery.KindSupervisorChanged); len(got) != 1 {
		t.Fatalf("supervisor_changed = %v", got)
	}
}

func TestTheGuardIsSharedAcrossReconnects(t *testing.T) {
	f := newRecoveryFixture(t)
	f.seedTopLevelRun(t)
	for range herdrrecovery.MaxAttempts + 1 {
		f.c.events.reconnect.Recover(testCtx(t), "local", "am")
	}
	if got := f.restart.restarted(); len(got) != herdrrecovery.MaxAttempts {
		t.Fatalf("the fuse must open after %d attempts, restarted %v", herdrrecovery.MaxAttempts, got)
	}
	if !slices.Equal(f.clock.slept, herdrrecovery.Backoff[:]) {
		t.Fatalf("backoff = %v", f.clock.slept)
	}
	done := f.emitted(t, herdrrecovery.KindRecoveryDone)
	if len(done) != herdrrecovery.MaxAttempts+1 || done[len(done)-1]["limited"] != true {
		t.Fatalf("the last report must be limited: %v", done)
	}
}

func TestConcurrentReconnectsShareOneGuardWithoutRacing(t *testing.T) {
	f := newRecoveryFixture(t)
	f.seedTopLevelRun(t)
	var wg sync.WaitGroup
	for range 2 * herdrrecovery.MaxAttempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.c.events.reconnect.Recover(context.Background(), "local", "am")
		}()
	}
	wg.Wait()
	if got := f.restart.restarted(); len(got) != herdrrecovery.MaxAttempts {
		t.Fatalf("concurrent reconnects must not outrun the fuse, restarted %v", got)
	}
}

func TestNothingIsPublishedWithoutAReport(t *testing.T) {
	f := newRecoveryFixture(t)
	f.c.events.reconnect.Recover(testCtx(t), "local", "am")
	if f.fenceReads() != 1 || len(f.lock.taken()) != 1 {
		t.Fatalf("an empty plan still takes the pass: fences=%d locks=%v", f.fenceReads(), f.lock.taken())
	}
	if got := f.emitted(t, herdrrecovery.KindRecoveryDone); len(got) != 0 {
		t.Fatalf("no report, no event: %v", got)
	}
	if got := f.opsAlerts(t); len(got) != 0 {
		t.Fatalf("no report, no ops_alert: %v", got)
	}
}

func TestAReconnectOfAnotherHostIsNotRecovered(t *testing.T) {
	f := newRecoveryFixture(t)
	f.seedTopLevelRun(t)
	f.auth.SetLive("m4p", 1)
	f.c.events.reconnect.Recover(testCtx(t), "m4p", "am")
	if f.fenceReads() != 0 || len(f.lock.taken()) != 0 || len(f.restart.restarted()) != 0 {
		t.Fatalf("a remote reconnect must not be recovered: fences=%d locks=%v restarted=%v", f.fenceReads(), f.lock.taken(), f.restart.restarted())
	}
}

func TestRecoveryWaitsForEveryProvider(t *testing.T) {
	for _, missing := range []string{"Authority", "PassLock", "Restarter", "Maintenance"} {
		t.Run(missing, func(t *testing.T) {
			f := newRecoveryFixture(t)
			f.seedTopLevelRun(t)
			in := &f.c.events.recovery
			switch missing {
			case "Authority":
				in.Authority = nil
			case "PassLock":
				in.PassLock = nil
			case "Restarter":
				in.Restarter = nil
			case "Maintenance":
				in.Maintenance = nil
			}
			f.c.events.reconnect.Recover(testCtx(t), "local", "am")
			if f.fenceReads() != 0 || len(f.lock.taken()) != 0 || len(f.restart.restarted()) != 0 || f.maint.asked != 0 {
				t.Fatalf("recovery ran without %s: fences=%d locks=%v restarted=%v", missing, f.fenceReads(), f.lock.taken(), f.restart.restarted())
			}
		})
	}
}

func TestAnUnreadableFenceStopsTheRecovery(t *testing.T) {
	f := newRecoveryFixture(t)
	f.seedTopLevelRun(t)
	f.auth.SetErr(errors.New("host gone"))
	f.c.events.reconnect.Recover(testCtx(t), "local", "am")
	if len(f.lock.taken()) != 0 || f.maint.asked != 0 || len(f.restart.restarted()) != 0 {
		t.Fatalf("locks=%v maintenance=%d restarted=%v", f.lock.taken(), f.maint.asked, f.restart.restarted())
	}
}

func TestARetiredHostHasNoFenceAndIsNotRecovered(t *testing.T) {
	f := newRecoveryFixture(t)
	f.seedTopLevelRun(t)
	f.auth.Retire(herdrrecovery.LocalHost)
	f.c.events.reconnect.Recover(testCtx(t), "local", "am")
	if len(f.lock.taken()) != 0 || f.maint.asked != 0 || len(f.restart.restarted()) != 0 {
		t.Fatalf("locks=%v maintenance=%d restarted=%v", f.lock.taken(), f.maint.asked, f.restart.restarted())
	}
}

func TestAMaintenanceReconnectIsLeftAlone(t *testing.T) {
	f := newRecoveryFixture(t)
	f.seedTopLevelRun(t)
	f.maint.upgrading = herdrrecovery.LocalHost
	f.c.events.reconnect.Recover(testCtx(t), "local", "am")
	if f.maint.asked == 0 || len(f.lock.taken()) != 0 || len(f.restart.restarted()) != 0 {
		t.Fatalf("maintenance=%d locks=%v restarted=%v", f.maint.asked, f.lock.taken(), f.restart.restarted())
	}
}

func TestRecoveryInputsArePendingUntilWiredThenMustBeUnlisted(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	wired := c.events.recovery
	t.Cleanup(func() { c.events.recovery = wired })
	if _, ok := c.events.reconnect.service(); !ok {
		t.Fatal("wired recovery service must be available")
	}
	if problems := pendingProblems(wired, "events.recovery", "pendingRecoveryInputs", pendingRecoveryInputs); len(problems) != 0 {
		t.Fatalf("wired recovery inputs: %v", problems)
	}
	problems := pendingProblems(wired, "events.recovery", "pendingRecoveryInputs", map[string]string{"PassLock": "test"})
	if len(problems) != 1 || !strings.Contains(problems[0], "events.recovery.PassLock 已接上") {
		t.Fatalf("problems=%v", problems)
	}
	c.events.recovery.Restarter = nil
	if _, ok := c.events.reconnect.service(); ok {
		t.Fatal("recovery must be unavailable without its restarter")
	}
	if got := c.events.inputProblems(); !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, "events.recovery.Restarter 是 nil") }) {
		t.Fatalf("the core validation must refuse a missing restarter: %v", got)
	}
}

type fenceWithError struct {
	*portstest.FakeHostAuthority
}

func (a fenceWithError) Fence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: herdrrecovery.LocalHost, Generation: 1}, errors.New("fence read failed")
}

func TestAFenceErrorStopsTheRecoveryEvenWhenAFenceCameBack(t *testing.T) {
	f := newRecoveryFixture(t)
	f.seedTopLevelRun(t)
	f.c.events.recovery.Authority = fenceWithError{f.auth}
	f.c.events.reconnect.Recover(testCtx(t), "local", "am")
	if len(f.lock.taken()) != 0 || f.maint.asked != 0 || len(f.restart.restarted()) != 0 {
		t.Fatalf("locks=%v maintenance=%d restarted=%v", f.lock.taken(), f.maint.asked, f.restart.restarted())
	}
}
