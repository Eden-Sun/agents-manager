package lateproof

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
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
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, native_session_id, transcript_path, started_at)
  VALUES ('r','b','running','idle','pane','s1','/t.jsonl','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at)
  VALUES ('t1','c','r','web','in_flight','unknown','2026-01-01T00:00:00.000Z');
`

type fakeClient struct{ h *fakeHost }

func (c fakeClient) ReadComposer(context.Context, string) (string, error) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	return c.h.screen, c.h.readErr
}

func (c fakeClient) ReadVisible(context.Context, string, uint32) (string, error) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	return c.h.visible, nil
}

type fakeHost struct {
	mu       sync.Mutex
	screen   string
	visible  string
	readErr  error
	evidence int
	evErr    error
	boxEmpty bool
	hooks    bool
	busy     bool
	events   []string
}

func (h *fakeHost) ClientFor(context.Context, db.Run) (Client, error) { return fakeClient{h}, nil }
func (h *fakeHost) Evidence(context.Context, string, delivery.Proof, uint64, string, string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.evidence, h.evErr
}

func (h *fakeHost) BoxEmpty(string, string, string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.boxEmpty
}

func (h *fakeHost) HasHookActivity(context.Context, ports.BotID, string, ports.TurnID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hooks
}

func (h *fakeHost) IsScreenBusy(string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.busy
}

func (h *fakeHost) log(s string) {
	h.mu.Lock()
	h.events = append(h.events, s)
	h.mu.Unlock()
}
func (h *fakeHost) EmitTurn(_ context.Context, t ports.TurnID) { h.log("emit " + t) }
func (h *fakeHost) ArmStall(_ context.Context, _ ports.RunID, _ ports.BotID, t ports.TurnID) {
	h.log("stall " + t)
}

func (h *fakeHost) ArmProgress(_ context.Context, _ ports.RunID, _ ports.BotID, t ports.TurnID) {
	h.log("progress " + t)
}

type fakeTasks struct {
	mu    sync.Mutex
	names []string
}

func (*fakeTasks) PortMode() ports.Mode { return ports.ModeReplay }
func (f *fakeTasks) Go(_ context.Context, name string, _ func(context.Context)) {
	f.mu.Lock()
	f.names = append(f.names, name)
	f.mu.Unlock()
}
func (*fakeTasks) Wait() {}

type env struct {
	t     *testing.T
	s     *Service
	h     *fakeHost
	store *db.CoreStore
	clock *portstest.FakeClock
	tasks *fakeTasks
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	h := &fakeHost{boxEmpty: true, evidence: 0}
	clock := portstest.NewFakeClock(time.Now().UnixMilli())
	tasks := &fakeTasks{}
	s := New(Deps{Store: store, Clock: clock, Tasks: tasks, Host: h, Every: time.Second, Times: 3})
	return &env{t: t, s: s, h: h, store: store, clock: clock, tasks: tasks}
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

func (e *env) scan(q string, dest ...any) {
	e.t.Helper()
	if err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(context.Background(), q)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return errors.New("no row")
		}
		return rows.Scan(dest...)
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) pending() Pending {
	return NewPending("claude", "pane", delivery.Proof{Kind: delivery.ProofEchoRow}, 0, 0, "prompt", "2026-01-01T00:00:00.000Z", e.clock.MonoNow())
}

func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", msg, got, want)
	}
}

func TestTheRegistryCapsAtMaxPendingAndExpiresWithoutWaiting(t *testing.T) {
	r := newRegistry()
	base := ports.MonoTime(1_000_000_000)
	p := func(noted ports.MonoTime) Pending {
		return NewPending("claude", "pane-test", delivery.Proof{}, 0, 0, "prompt", "s", noted)
	}
	for n := 0; n < 1000; n++ {
		noted := base + ports.MonoTime(n)*ports.MonoTime(time.Millisecond)
		r.insert(fmt.Sprintf("run-%d", n), p(noted), noted)
	}
	eq(t, len(r.byRun), MaxPending, "oldest evicted at the cap")
	if _, ok := r.byRun["run-0"]; ok {
		t.Fatal("oldest survived")
	}
	if _, ok := r.byRun["run-999"]; !ok {
		t.Fatal("newest evicted")
	}
	active := map[ports.RunID]bool{}
	for n := 0; n < 1000; n++ {
		active[fmt.Sprintf("run-%d", n)] = true
	}
	expired := base + 999*ports.MonoTime(time.Millisecond) + ports.MonoTime(ClaimWithin) + ports.MonoTime(time.Millisecond)
	eq(t, r.sweep(expired, active), MaxPending, "ttl")
	eq(t, len(r.byRun), 0, "emptied")
	c := newRegistry()
	c.insert("done", p(base), base)
	eq(t, c.sweep(base, map[ports.RunID]bool{}), 1, "finished run dropped at once")
}

func TestOwedTakeOnlyClaimsAPendingBoundToTheSameTurn(t *testing.T) {
	r := newRegistry()
	base := ports.MonoTime(1)
	r.insert("run-1", NewPending("claude", "p", delivery.Proof{}, 0, 0, "x", "s", base), base)
	if _, ok := r.takeForTurn("run-1", "turn-1"); ok {
		t.Fatal("unbound pending claimed")
	}
	r.bind("run-1", "turn-2")
	if _, ok := r.takeForTurn("run-1", "turn-1"); ok {
		t.Fatal("another turn claimed it")
	}
	if _, ok := r.byRun["run-1"]; !ok {
		t.Fatal("pending dropped")
	}
	if _, ok := r.takeForTurn("run-1", "turn-2"); !ok {
		t.Fatal("same turn cannot claim")
	}
}

func TestEachServiceHasItsOwnRegistry(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	a.s.Note("left-behind", a.pending())
	eq(t, b.s.PendingCount(), 0, "other service")
	eq(t, a.s.PendingCount(), 1, "own service")
}

func TestAClaimAfterTheWindowFindsNothing(t *testing.T) {
	e := newEnv(t)
	e.s.Note("r", e.pending())
	e.clock.Advance(ClaimWithin + time.Second)
	e.s.Arm("r", "b", "t1")
	eq(t, len(e.tasks.names), 0, "armed an expired pending")
	e.s.Note("r", e.pending())
	e.s.Arm("r", "b", "t1")
	eq(t, len(e.tasks.names), 1, "armed")
	e.s.Arm("r", "b", "t1")
	eq(t, len(e.tasks.names), 1, "claimed twice")
}

func TestLookStopsWhenTheTurnLeftUnknownOrTheRunMoved(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookWait, "box empty but nothing happening")
	other := e.pending()
	other.Pane = "elsewhere"
	eq(t, e.s.Look(ctx, "b", "t1", other), LookStop, "pane changed")
	eq(t, e.s.Look(ctx, "b", "nope", e.pending()), LookStop, "unknown turn")
	e.exec("UPDATE turns SET delivery='ok' WHERE id='t1'")
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookStop, "already promoted")
}

func TestLookStopsWhenTheTranscriptSessionChanged(t *testing.T) {
	e := newEnv(t)
	p := e.pending()
	p.Proof = delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: "/t.jsonl", SessionID: "old"}
	eq(t, e.s.Look(context.Background(), "b", "t1", p), LookStop, "session")
}

func TestLookSeesNewEvidenceAsSubmittedAndAnActiveBotAsActive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.h.evidence = 1
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookSubmitted, "evidence grew")
	e.h.evidence = 0
	e.h.hooks = true
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookActive, "hook activity")
	e.h.hooks = false
	e.h.visible, e.h.busy = "spinner", true
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookActive, "spinner")
	e.h.busy = false
	e.exec("UPDATE runs SET agent_status='working'")
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookActive, "herdr working")
}

func TestLookWaitsOnUnreadableScreenFailedEvidenceOrANonEmptyBox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.h.readErr = errors.New("gone")
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookWait, "unreadable")
	e.h.readErr = nil
	e.h.evErr = errors.New("log unreadable")
	e.h.evidence = 5
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookWait, "evidence error is never zero")
	e.h.evErr = nil
	e.h.evidence = 0
	e.h.boxEmpty = false
	e.h.hooks = true
	eq(t, e.s.Look(ctx, "b", "t1", e.pending()), LookWait, "draft still in the box")
}

func TestPromoteOnlyMovesAnInFlightUnknownTurnOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	moved, err := e.s.Promote(ctx, "t1", delivery.Delivered{Kind: delivery.Submitted})
	if err != nil || !moved {
		t.Fatalf("first: %v %v", moved, err)
	}
	var d string
	var verified, resend int
	e.scan("SELECT delivery, delivery_verified, auto_resend FROM turns WHERE id='t1'", &d, &verified, &resend)
	eq(t, d, "ok", "delivery")
	eq(t, verified, 1, "verified")
	eq(t, resend, 0, "auto resend off")
	moved, _ = e.s.Promote(ctx, "t1", delivery.Delivered{Kind: delivery.Unverified})
	eq(t, moved, false, "second promote")
}

func TestWatchPromotesOnEvidenceThenWakesStallAndProgress(t *testing.T) {
	e := newEnv(t)
	e.s.d.Clock = e.clock
	e.h.evidence = 1
	done := make(chan *delivery.Delivered, 1)
	go func() { done <- e.s.Watch(context.Background(), "r", "b", "t1", e.pending()) }()
	for len(done) == 0 {
		e.clock.Advance(time.Second)
		time.Sleep(time.Millisecond)
	}
	how := <-done
	if how == nil || how.Kind != delivery.Submitted {
		t.Fatalf("how = %+v", how)
	}
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	eq(t, fmt.Sprint(e.h.events), "[emit t1 stall t1 progress t1]", "follow-ups")
}

func TestWatchGivesUpAfterTheLastCheckAndLeavesTheTurnUnknown(t *testing.T) {
	e := newEnv(t)
	done := make(chan *delivery.Delivered, 1)
	go func() { done <- e.s.Watch(context.Background(), "r", "b", "t1", e.pending()) }()
	for len(done) == 0 {
		e.clock.Advance(time.Second)
		time.Sleep(time.Millisecond)
	}
	if <-done != nil {
		t.Fatal("promoted without evidence")
	}
	var d string
	e.scan("SELECT delivery FROM turns WHERE id='t1'", &d)
	eq(t, d, "unknown", "delivery")
}

func TestPersistThenRecoverRearmsAnUnknownTurnAndDropsAChangedSession(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.pending()
	if err := e.s.PersistPendingAt(ctx, "r", p, "2026-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	var kind, expires string
	e.scan("SELECT proof_kind, expires_at FROM late_proof_pending WHERE run_id='r'", &kind, &expires)
	eq(t, kind, "echo_row", "kind")
	eq(t, expires, "2026-01-01T00:10:00.000Z", "ttl")
	n, err := e.s.RecoverAtStartupAt(ctx, "2026-01-01T00:05:00.000Z")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, n, 1, "restored")
	eq(t, len(e.tasks.names), 1, "watcher armed")
	n, _ = e.s.RecoverAtStartupAt(ctx, "2026-01-01T00:11:00.000Z")
	eq(t, n, 0, "expired")
	var left int
	e.scan("SELECT COUNT(*) FROM late_proof_pending", &left)
	eq(t, left, 0, "expired row pruned")

	tp := p
	tp.Proof = delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: "/t.jsonl", SessionID: "s1"}
	if err := e.s.PersistPendingAt(ctx, "r", tp, "2026-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE runs SET native_session_id='other'")
	n, _ = e.s.RecoverAtStartupAt(ctx, "2026-01-01T00:01:00.000Z")
	eq(t, n, 0, "changed session")
	e.scan("SELECT COUNT(*) FROM late_proof_pending", &left)
	eq(t, left, 0, "changed session row deleted")
}

func TestPersistRefusesARunWithoutAnInFlightTurn(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET status='failed'")
	if err := e.s.PersistPendingAt(context.Background(), "r", e.pending(), "2026-01-01T00:00:00.000Z"); err == nil {
		t.Fatal("persisted without a turn")
	}
}

func TestOwedWriteRestoresFromTheDurableRowWhenNothingIsInMemory(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.s.PersistPendingAt(ctx, "r", e.pending(), "2026-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	ok, err := e.s.restoreOwedFromDurableAt(ctx, "r", "b", "t1", "2026-01-01T00:01:00.000Z")
	if err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	ok, _ = e.s.restoreOwedFromDurableAt(ctx, "r", "b", "t1", "2026-01-01T00:20:00.000Z")
	eq(t, ok, false, "expired row")
}

func TestSweepDropsDurableRowsOfFinishedTurnsAndMemoryOfInactiveRuns(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.s.PersistPendingAt(ctx, "r", e.pending(), db.Now()); err != nil {
		t.Fatal(err)
	}
	e.s.Note("r", e.pending())
	e.s.Note("ghost", e.pending())
	mem, dur, err := e.s.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, mem, 1, "ghost run dropped from memory")
	eq(t, dur, int64(0), "live durable row kept")
	e.exec("UPDATE turns SET status='failed'")
	_, dur, _ = e.s.Sweep(ctx)
	eq(t, dur, int64(1), "finished turn's row pruned")
}

func TestPromoteNeverTreatsTheZeroDeliveredAsEvidence(t *testing.T) {
	e := newEnv(t)
	moved, err := e.s.Promote(context.Background(), "t1", delivery.Delivered{})
	if err != nil || moved {
		t.Fatalf("zero value must not promote: %v %v", moved, err)
	}
}
