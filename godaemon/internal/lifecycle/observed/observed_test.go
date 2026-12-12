package observed

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','k8','claude','h1','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c','b','t');
INSERT INTO runs (id, bot_id, state, agent_status, agent_status_since, pane_id, herdr_session, started_at, host)
  VALUES ('r','b','running','working','2020-01-01T00:00:00.000Z','pane','test','2020-01-01T00:00:00.000Z','local');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at, native_turn_id)
  VALUES ('t1','c','r','web','completed','ok','2020-01-01T00:00:00.000Z','2020-01-01T00:00:01.000Z','n1');
`

const (
	idleScreen = "hello\n❯ \n  ⏵⏵ accept edits on"
	busyScreen = "working\n❯ \n  ⏵⏵ accept edits on · esc to interrupt"
)

type fakeClient struct {
	e *env
}

func (c fakeClient) Fence() ports.HostFence { return ports.HostFence{HostID: "local", Generation: 1} }
func (c fakeClient) Read(_ context.Context, pane, source string, _ uint32) (PaneRead, error) {
	c.e.mu.Lock()
	defer c.e.mu.Unlock()
	if c.e.screen == readError {
		return PaneRead{}, errors.New("read failed")
	}
	return PaneRead{Text: c.e.screen, PaneID: pane, Source: source, Format: "text"}, nil
}
func (c fakeClient) AgentStatus(context.Context, string) (string, bool, error) {
	c.e.mu.Lock()
	defer c.e.mu.Unlock()
	return c.e.live, true, nil
}

type fakeHost struct{ e *env }

func (h fakeHost) ClientFor(context.Context, db.Run) (Client, error) { return fakeClient(h), nil }
func (h fakeHost) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}
func (h fakeHost) TargetEpoch(context.Context, ports.HostFence) (int64, bool) { return 1, true }
func (h fakeHost) BotStatusChanged(context.Context, ports.BotID) {
	h.e.mu.Lock()
	h.e.pushed++
	h.e.mu.Unlock()
}
func (h fakeHost) ScheduleFlushQueued(ports.BotID) {
	h.e.mu.Lock()
	h.e.flushes++
	h.e.mu.Unlock()
}
func (h fakeHost) KnownBackgroundJobs(ports.RunID) (uint32, bool) {
	h.e.mu.Lock()
	defer h.e.mu.Unlock()
	return h.e.jobs, h.e.jobsKnown
}
func (h fakeHost) BlockedReasonSet(ports.RunID) bool {
	h.e.mu.Lock()
	defer h.e.mu.Unlock()
	return h.e.blockedReason
}
func (h fakeHost) ForgetBlockedReason(ports.RunID) {}
func (h fakeHost) ForgetChildAlerts(ports.BotID)   {}

type fakeScreen struct{}

func (fakeScreen) IsScreenBusy(t string) bool { return strings.Contains(t, "esc to interrupt") }
func (fakeScreen) StillBusy(t string) bool    { return strings.Contains(t, "esc to interrupt") }
func (fakeScreen) PaneAwaitsInput(_, t string) bool {
	return strings.Contains(t, "❯")
}
func (fakeScreen) ComposerVisible(t string) bool { return strings.Contains(t, "❯") }
func (fakeScreen) ComposerStatusRows(tail []string) ([]string, []string, bool) {
	var footer []string
	seen := false
	for _, l := range tail {
		if strings.HasPrefix(l, "❯") {
			seen = true
		} else if seen {
			footer = append(footer, l)
		}
	}
	return nil, footer, seen
}
func (fakeScreen) ActiveStatusRow(l string) bool { return strings.Contains(l, "✻") }

type env struct {
	t     *testing.T
	tr    *Tracker
	store *db.CoreStore
	clock *portstest.FakeClock
	mu    sync.Mutex

	screen        string
	live          string
	jobs          uint32
	jobsKnown     bool
	pushed        int
	flushes       int
	blockedReason bool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	e := &env{t: t, store: store, screen: idleScreen, live: "idle", jobsKnown: true}
	e.clock = portstest.NewFakeClock(time.Now().UnixMilli())
	e.tr = New(Deps{Store: store, Clock: e.clock, Locks: appstate.NewBotLocks(), Host: fakeHost{e}, Screen: fakeScreen{},
		Compacting: compacting.New(), Interrupt: "interrupted by user"})
	return e
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) run() db.Run {
	e.t.Helper()
	var r *db.Run
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](context.Background(), q, "r")
		return err
	}); err != nil || r == nil {
		e.t.Fatal(err)
	}
	return *r
}

func (e *env) status() string { return e.run().AgentStatus }

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}

func (e *env) settle() bool {
	e.t.Helper()
	ok, err := e.tr.SettleStaleWorking(context.Background(), e.run())
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func TestARunStuckAtWorkingAfterItsTurnEndedIsSettledByTheSweep(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET native_turn_id=NULL")
	if !e.settle() {
		t.Fatal("not settled")
	}
	eq(t, e.status(), "idle", "status")
	eq(t, e.flushes, 1, "flush scheduled")
	eq(t, e.pushed, 1, "status pushed")
	var n int
	_ = e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT COUNT(*) FROM claude_idle_receipts WHERE run_id='r'")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	})
	eq(t, n, 1, "idle receipt written")
}

func TestAStopReceivedTurnSettlesOnlyAfterTwoIdleReadsInTheShortWindow(t *testing.T) {
	e := newEnv(t)
	if e.settle() {
		t.Fatal("first read settled")
	}
	e.clock.Advance(3 * time.Second)
	if !e.settle() {
		t.Fatal("second read did not settle")
	}
}

func TestTheShortWindowNeedsExplicitEndEvidence(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET native_turn_id=NULL")
	e.exec("UPDATE runs SET agent_status_since=?", time.Now().UTC().Add(-30*time.Second).Format("2006-01-02T15:04:05.000Z"))
	e.exec("UPDATE turns SET completed_at=?", time.Now().UTC().Add(-30*time.Second).Format("2006-01-02T15:04:05.000Z"))
	if e.settle() {
		t.Fatal("settled inside the long window without end evidence")
	}
}

func TestABusyFooterBlocksTheSettle(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET native_turn_id=NULL")
	e.screen = busyScreen
	if e.settle() {
		t.Fatal("settled a busy pane")
	}
	eq(t, e.status(), "working", "status")
}

func TestBackgroundJobsBlockTheSettle(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET native_turn_id=NULL")
	e.jobs = 2
	if e.settle() {
		t.Fatal("settled with background jobs")
	}
}

func TestAnUnknownBackgroundCountIsNotIdleEvidence(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET native_turn_id=NULL")
	e.jobsKnown = false
	if e.settle() {
		t.Fatal("settled without a background read")
	}
}

func TestAnInFlightTurnOrANonWorkingRunIsLeftAlone(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET native_turn_id=NULL")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t2','c','r','web','in_flight','ok','2020-01-02T00:00:00.000Z')")
	if e.settle() {
		t.Fatal("settled under an in-flight turn")
	}
	e.exec("DELETE FROM turns WHERE id='t2'")
	e.exec("UPDATE runs SET agent_status='blocked'")
	if e.settle() {
		t.Fatal("settled a blocked run")
	}
}

func TestARecentToolHookKeepsStaleWorking(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET native_turn_id=NULL")
	e.exec(`INSERT INTO hook_events (bot_id, provider, source, received_at, processed_at, body_json)
	  VALUES ('b','claude','hook','2999-01-01T00:00:00.000Z','2999-01-01T00:00:00.000Z','{"run_id":"r","payload":{"hook_event_name":"PreToolUse"}}')`)
	if e.settle() {
		t.Fatal("settled despite a fresh tool hook")
	}
}

func TestAFreshHookPreCompactHoldsTheSettle(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET native_turn_id=NULL")
	e.exec(`INSERT INTO hook_events (bot_id, provider, source, received_at, processed_at, body_json)
	  VALUES ('b','claude','hook',strftime('%Y-%m-%dT%H:%M:%fZ','now','-1 minutes'),NULL,'{"run_id":"r","payload":{"hook_event_name":"PreCompact"}}')`)
	if e.settle() {
		t.Fatal("settled during a compaction")
	}
}

func idleReceiptRun(e *env) {
	e.exec("UPDATE turns SET native_turn_id=NULL")
	if !e.settle() {
		e.t.Fatal("setup settle failed")
	}
}

func TestAnIdleReceiptWithAnIdlePaneReportsIdle(t *testing.T) {
	e := newEnv(t)
	idleReceiptRun(e)
	got, err := e.tr.ClaudeWorkingReport(context.Background(), e.run())
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, ReportIdle, "report")
}

func TestABusyPaneUnderAnIdleReceiptReportsWorking(t *testing.T) {
	e := newEnv(t)
	idleReceiptRun(e)
	e.screen = busyScreen
	got, _ := e.tr.ClaudeWorkingReport(context.Background(), e.run())
	eq(t, got, ReportWorking, "report")
}

func TestNewTurnActivityAfterTheReceiptReportsWorking(t *testing.T) {
	e := newEnv(t)
	idleReceiptRun(e)
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t2','c','r','web','in_flight','ok','2021-01-01T00:00:00.000Z')")
	got, _ := e.tr.ClaudeWorkingReport(context.Background(), e.run())
	eq(t, got, ReportWorking, "report")
}

func TestARunWithoutAReceiptOrNotIdleHasNoReport(t *testing.T) {
	e := newEnv(t)
	got, _ := e.tr.ClaudeWorkingReport(context.Background(), e.run())
	eq(t, got, NoReceipt, "working run")
	e.exec("UPDATE runs SET agent_status='idle'")
	got, _ = e.tr.ClaudeWorkingReport(context.Background(), e.run())
	eq(t, got, NoReceipt, "idle run without receipt")
}

func TestAnUnreadablePaneIsUnknownNotIdle(t *testing.T) {
	e := newEnv(t)
	got := e.tr.ClaudeIdleEvidence("r", nil, nil)
	eq(t, got, EvidenceUnknown, "no screen")
}

func TestIdleEvidenceNeedsAKnownBackgroundCount(t *testing.T) {
	e := newEnv(t)
	s := idleScreen
	zero := uint32(0)
	eq(t, e.tr.ClaudeIdleEvidence("r", &s, &zero), EvidenceIdle, "known")
	eq(t, e.tr.ClaudeIdleEvidence("r", &s, nil), EvidenceUnknown, "unknown")
	one := uint32(1)
	eq(t, e.tr.ClaudeIdleEvidence("r", &s, &one), EvidenceWorking, "jobs")
	slash := "  ❯ /help  describes\nmore"
	eq(t, e.tr.ClaudeIdleEvidence("r", &slash, &zero), EvidenceWorking, "slash menu")
}

func TestIdleSeenNeedsASecondReadBetweenTwoAndThirtySeconds(t *testing.T) {
	e := newEnv(t)
	if e.tr.idleSeenBefore("r", "s") {
		t.Fatal("first read counted")
	}
	e.clock.Advance(time.Second)
	if e.tr.idleSeenBefore("r", "s") {
		t.Fatal("read inside two seconds counted")
	}
	e.clock.Advance(2 * time.Second)
	if !e.tr.idleSeenBefore("r", "s") {
		t.Fatal("second read did not count")
	}
	e.tr.idleSeenBefore("r", "s")
	e.clock.Advance(time.Minute)
	if e.tr.idleSeenBefore("r", "s") {
		t.Fatal("stale first read counted")
	}
}

func observeAs(e *env, turn string) {
	e.t.Helper()
	e.exec("UPDATE runs SET agent_status='idle'")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t9','c','r','web','in_flight','ok','2021-01-01T00:00:00.000Z')")
	st, err := e.tr.capture(context.Background(), e.run())
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.tr.Observe(context.Background(), fakeClient{e}, st, turn, "claude", busyScreen); err != nil {
		e.t.Fatal(err)
	}
}

func TestALiveBusyFooterRepairsAnIdleCacheAndKeepsAReceipt(t *testing.T) {
	e := newEnv(t)
	observeAs(e, "t9")
	eq(t, e.status(), "working", "status")
	if _, ok := e.tr.receipt("r"); !ok {
		t.Fatal("no receipt kept")
	}
	eq(t, e.pushed, 1, "pushed")
}

func TestAMenuOrANonClaudeKindNeverRepairs(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status='idle'")
	st, _ := e.tr.capture(context.Background(), e.run())
	_ = e.tr.Observe(context.Background(), fakeClient{e}, st, "t9", "codex", busyScreen)
	eq(t, e.status(), "idle", "codex repaired")
}

func TestARepairIsRefusedWhenTheTurnIsNotOursOrNotDelivered(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status='idle'")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t9','c','r','web','in_flight','unknown','2021-01-01T00:00:00.000Z')")
	st, _ := e.tr.capture(context.Background(), e.run())
	_ = e.tr.Observe(context.Background(), fakeClient{e}, st, "t9", "claude", busyScreen)
	eq(t, e.status(), "idle", "undelivered turn repaired")
	e.exec("UPDATE turns SET delivery='ok' WHERE id='t9'")
	_ = e.tr.Observe(context.Background(), fakeClient{e}, st, "other", "claude", busyScreen)
	eq(t, e.status(), "idle", "foreign turn repaired")
}

func TestFinishRestoresIdleOnlyForTheTurnThatRepairedIt(t *testing.T) {
	e := newEnv(t)
	observeAs(e, "t9")
	e.exec("UPDATE turns SET status='completed', completed_at='2020-01-01T00:00:01.000Z' WHERE id='t9'")
	e.screen = idleScreen
	if done, err := e.tr.Finish(context.Background(), "r", "other"); err != nil || !done {
		t.Fatalf("foreign turn: %v %v", done, err)
	}
	eq(t, e.status(), "working", "foreign finish touched the run")
	done, err := e.tr.Finish(context.Background(), "r", "t9")
	if err != nil || !done {
		t.Fatalf("finish: %v %v", done, err)
	}
	eq(t, e.status(), "idle", "status")
	if _, ok := e.tr.receipt("r"); ok {
		t.Fatal("receipt kept")
	}
	eq(t, e.flushes, 1, "flush")
}

func TestFinishKeepsTheReceiptWhileThePaneIsStillBusyOrShowsAMenu(t *testing.T) {
	e := newEnv(t)
	observeAs(e, "t9")
	e.exec("UPDATE turns SET status='completed', completed_at='2020-01-01T00:00:01.000Z' WHERE id='t9'")
	e.screen = busyScreen
	done, _ := e.tr.Finish(context.Background(), "r", "t9")
	if done {
		t.Fatal("finished on a busy pane")
	}
	eq(t, e.status(), "working", "status")
}

func TestAReceiptFromAnotherSessionIsForgottenNotApplied(t *testing.T) {
	e := newEnv(t)
	observeAs(e, "t9")
	e.exec("UPDATE runs SET native_session_id='moved'")
	e.exec("UPDATE turns SET status='completed', completed_at='2020-01-01T00:00:01.000Z' WHERE id='t9'")
	done, _ := e.tr.Finish(context.Background(), "r", "t9")
	if !done {
		t.Fatal("not done")
	}
	if _, ok := e.tr.receipt("r"); ok {
		t.Fatal("stale receipt survived")
	}
	eq(t, e.status(), "working", "status")
}

func TestNeededOnlyForIdleUnknownOrAForeignWorkingReceipt(t *testing.T) {
	e := newEnv(t)
	r := e.run()
	if e.tr.Needed(r, "t1") {
		t.Fatal("working run without receipt needs observing")
	}
	r.AgentStatus = "unknown"
	if !e.tr.Needed(r, "t1") {
		t.Fatal("unknown does not")
	}
	r.AgentStatus = "blocked"
	if e.tr.Needed(r, "t1") {
		t.Fatal("blocked does")
	}
}

func TestRetainMenuReceiptsDropsFinishedRuns(t *testing.T) {
	e := newEnv(t)
	e.tr.put("menu:gone", owner{})
	e.tr.put("menu:r", owner{})
	e.tr.put("fblocked:gone", owner{})
	e.tr.RetainMenuReceipts([]string{"r"})
	if _, ok := e.tr.receipt("menu:gone"); ok {
		t.Fatal("kept menu:gone")
	}
	if _, ok := e.tr.receipt("fblocked:gone"); ok {
		t.Fatal("kept fblocked:gone")
	}
	if _, ok := e.tr.receipt("menu:r"); !ok {
		t.Fatal("dropped a live run")
	}
}
