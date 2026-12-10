package controller

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type fakeFeed struct {
	mu   sync.Mutex
	subs []chan FeedItem
	n    atomic.Int32
}

func (f *fakeFeed) Subscribe() (<-chan FeedItem, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan FeedItem, 8)
	f.subs = append(f.subs, ch)
	f.n.Add(1)
	return ch, func() {}
}

func (f *fakeFeed) send(it FeedItem) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.subs {
		ch <- it
	}
}

type fakeSegments struct {
	mu          sync.Mutex
	calls       []string
	classifyErr error
	panicOnce   atomic.Bool
	block       chan struct{}
	inside      atomic.Int32
	maxInside   atomic.Int32
}

func (f *fakeSegments) note(name string) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
}

func (f *fakeSegments) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeSegments) ClassifyRoles(context.Context) error {
	f.note("roles_classify")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.classifyErr
}
func (f *fakeSegments) CoalescePatrol(context.Context) error {
	f.note("roles_coalesce_patrol")
	return nil
}
func (f *fakeSegments) ResponderUnavailable(context.Context) bool {
	f.note("responder_unavailable")
	return true
}
func (f *fakeSegments) ReassignStaleApprovals(_ context.Context, unavailable bool) {
	if unavailable {
		f.note("reassign_stale_approvals")
	}
}
func (f *fakeSegments) ResponderNotify(context.Context) { f.note("responder_notify") }
func (f *fakeSegments) Watchdog(ctx context.Context) {
	n := f.inside.Add(1)
	defer f.inside.Add(-1)
	for {
		m := f.maxInside.Load()
		if n <= m || f.maxInside.CompareAndSwap(m, n) {
			break
		}
	}
	f.note("watchdog")
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
		}
	}
}
func (f *fakeSegments) ResponderWatchdog(context.Context) { f.note("responder_watchdog") }
func (f *fakeSegments) IdleSleep(context.Context) {
	f.note("idle_sleep")
	if f.panicOnce.CompareAndSwap(true, false) {
		panic("test-injected supervisor controller panic")
	}
}
func (f *fakeSegments) PrimaryKeepWarm(context.Context) { f.note("primary_keep_warm") }

type rtEnv struct {
	*env
	feed *fakeFeed
	seg  *fakeSegments
	rec  *policy.Recorder
	rt   *Runtime
}

func newRtEnv(t *testing.T) *rtEnv {
	e := newEnv(t, "")
	r := &rtEnv{env: e, feed: &fakeFeed{}, seg: &fakeSegments{}, rec: policy.NewRecorder(time.Now)}
	rt, err := NewRuntime(e.c, RuntimeDeps{
		Feed: r.feed, Segments: r.seg, Timing: r.rec,
		Tick: 5 * time.Millisecond, Retry: 5 * time.Millisecond, Respawn: []time.Duration{5 * time.Millisecond},
		Panic: []time.Duration{5 * time.Millisecond}, Backfill: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.rt = rt
	return r
}

func (r *rtEnv) generation() int64 {
	r.t.Helper()
	sup, err := store.GetOrInit(r.ctx, r.s)
	if err != nil {
		r.t.Fatal(err)
	}
	return sup.Generation
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestNewRuntimeRefusesMissingDependencies(t *testing.T) {
	_, err := NewRuntime(nil, RuntimeDeps{})
	if !errors.Is(err, ErrMissingRuntimeDeps) {
		t.Fatal(err)
	}
}

func TestATickRunsEverySegmentInTheRustOrderAndRecordsTheirTimes(t *testing.T) {
	r := newRtEnv(t)
	if !r.rt.TickOnce(r.ctx) {
		t.Fatal("ran")
	}
	want := []string{"roles_classify", "roles_coalesce_patrol", "responder_unavailable", "reassign_stale_approvals", "responder_notify", "watchdog", "responder_watchdog", "idle_sleep", "primary_keep_warm"}
	if got := r.seg.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	if r.judge.sweeps != 1 {
		t.Error("judge stuck sweep runs between block_stale_queues and drain_queue")
	}
	snap := r.rec.Snapshot(time.Now())
	for _, k := range []string{"quota_policy", "reconcile", "resume_quota_blocked", "block_stale_queues", "judge_stuck_sweep", "drain_queue", "recover_unacked", "notify", "idle_sleep"} {
		if _, ok := snap[policy.SegmentKey(k)]; !ok {
			t.Errorf("segment %s not timed", k)
		}
	}
	if _, ok := snap[policy.TickTotal]; !ok {
		t.Error("tick total")
	}
}

func TestATickIsNeverReentered(t *testing.T) {
	r := newRtEnv(t)
	r.seg.block = make(chan struct{})
	done := make(chan bool)
	go func() { done <- r.rt.TickOnce(r.ctx) }()
	eventually(t, "first tick reached watchdog", func() bool { return r.seg.inside.Load() == 1 })
	if r.rt.TickOnce(r.ctx) {
		t.Fatal("a second tick while one is running must not start")
	}
	close(r.seg.block)
	if !<-done {
		t.Fatal("first tick finished")
	}
	if r.seg.maxInside.Load() != 1 {
		t.Fatal("reentered")
	}
}

func TestACancelledTickStopsBeforeTheNextSegment(t *testing.T) {
	r := newRtEnv(t)
	r.seg.block = make(chan struct{})
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() { r.rt.TickOnce(ctx); close(done) }()
	eventually(t, "inside watchdog", func() bool { return r.seg.inside.Load() == 1 })
	cancel()
	<-done
	got := r.seg.snapshot()
	if got[len(got)-1] != "watchdog" {
		t.Fatalf("segments after cancel ran: %v", got)
	}
}

func TestAFailingClassifyIsCountedAndAGoodOneClearsIt(t *testing.T) {
	r := newRtEnv(t)
	r.seg.classifyErr = errBoom
	r.rt.TickOnce(r.ctx)
	r.rt.TickOnce(r.ctx)
	if r.rt.ClassifyFailures() != 2 {
		t.Fatalf("counted: %d", r.rt.ClassifyFailures())
	}
	r.seg.mu.Lock()
	r.seg.classifyErr = nil
	r.seg.mu.Unlock()
	r.rt.TickOnce(r.ctx)
	if r.rt.ClassifyFailures() != 0 {
		t.Fatal("a good one clears it")
	}
}

func TestOneLoopPerGenerationAndCancelJoinsIt(t *testing.T) {
	r := newRtEnv(t)
	gen := r.generation()
	ctx, cancel := context.WithCancel(r.ctx)
	if !r.rt.Spawn(ctx, gen) || r.rt.Spawn(ctx, gen) {
		t.Fatal("second spawn of the same generation is a no-op")
	}
	eventually(t, "ticking", func() bool { return len(r.seg.snapshot()) > 0 })
	cancel()
	r.rt.Wait()
	if r.rt.LiveGeneration() != -1 {
		t.Fatal("latch released on exit")
	}
	if r.feed.n.Load() != 1 {
		t.Fatal("one loop")
	}
	if r.rt.Spawn(ctx, gen) {
		t.Fatal("a cancelled context never spawns")
	}
}

func TestAControllerRetriesAFailedGenerationReadThenReleasesItsLatchWhenSuperseded(t *testing.T) {
	r := newRtEnv(t)
	gen := r.generation()
	r.exec("UPDATE supervisors SET generation='unreadable'")
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	r.rt.Spawn(ctx, gen)
	time.Sleep(50 * time.Millisecond)
	if r.rt.LiveGeneration() != gen || len(r.seg.snapshot()) != 0 {
		t.Fatal("an unreadable generation skips ticks but keeps the loop")
	}
	r.exec("UPDATE supervisors SET generation=?", gen)
	eventually(t, "ticks resume", func() bool { return len(r.seg.snapshot()) > 0 })
	r.exec("UPDATE supervisors SET generation=?", gen+1)
	eventually(t, "retired", func() bool { return r.rt.LiveGeneration() == -1 })
	r.rt.Wait()
}

func TestAPanickingControllerIsRestartedWithoutLosingItsGeneration(t *testing.T) {
	r := newRtEnv(t)
	gen := r.generation()
	r.seg.panicOnce.Store(true)
	ctx, cancel := context.WithCancel(r.ctx)
	r.rt.Spawn(ctx, gen)
	eventually(t, "restarted", func() bool { return r.feed.n.Load() >= 2 })
	if r.rt.LiveGeneration() != gen {
		t.Fatal("generation kept")
	}
	if r.rt.Spawn(ctx, gen) {
		t.Fatal("still latched")
	}
	cancel()
	r.rt.Wait()
}

func TestAnUnreadableSupervisorRowAtBootIsRetriedUntilTheControllerStarts(t *testing.T) {
	r := newRtEnv(t)
	gen := r.generation()
	r.exec("UPDATE supervisors SET generation='unreadable'")
	ctx, cancel := context.WithCancel(r.ctx)
	r.rt.Respawn(ctx)
	time.Sleep(30 * time.Millisecond)
	if r.rt.LiveGeneration() != -1 {
		t.Fatal("not started while unreadable")
	}
	r.exec("UPDATE supervisors SET generation=?", gen)
	eventually(t, "started", func() bool { return r.rt.LiveGeneration() == gen })
	cancel()
	r.rt.Wait()
}

func TestTurnEventsSettleWorkersButNotManagersAndALagReconciles(t *testing.T) {
	r := newRtEnv(t)
	a, turn := r.finishedTurn("w1", "crid-ev", "completed", sp("做完了"), true, 0)
	mgrA, mgrTurn := r.finishedTurn("patrol", "crid-mgr", "completed", sp("ok"), true, 0)
	r.rt.HandleTurnEvent(r.ctx, TurnEvent{BotID: "patrol", TurnID: mgrTurn, Status: "completed", Done: true})
	r.rt.HandleTurnEvent(r.ctx, TurnEvent{BotID: "w1", TurnID: turn, Status: "completed", Done: false})
	if r.get(a.ID).Status != "delivered" || r.get(mgrA.ID).Status != "delivered" {
		t.Fatal("not-done and manager events are ignored")
	}
	r.rt.HandleTurnEvent(r.ctx, TurnEvent{BotID: "w1", TurnID: turn, Status: "completed", Done: true})
	if r.get(a.ID).Status != "awaiting_review" {
		t.Fatal("a worker's done event settles")
	}

	b, bTurn := r.finishedTurn("w2", "crid-lag", "completed", sp("也做完了"), true, 0)
	r.rt.d.Tick = time.Hour
	ctx, cancel := context.WithCancel(r.ctx)
	r.rt.Spawn(ctx, r.generation())
	eventually(t, "subscribed", func() bool { return r.feed.n.Load() == 1 })
	_ = bTurn
	r.feed.send(FeedItem{Lagged: 3})
	eventually(t, "lag reconciles from the DB", func() bool { return r.get(b.ID).Status == "awaiting_review" })
	cancel()
	r.rt.Wait()
}

func TestTheBackfillRunsOncePerHostAndRetriesAfterAFailure(t *testing.T) {
	r := newRtEnv(t)
	r.parked("w1", "2999-01-01T00:00:00Z", "2026-09-16T00:00:01Z")
	r.quota.identErr = errBoom
	ctx, cancel := context.WithCancel(r.ctx)
	r.rt.BackfillQuotaLimitsOnce(ctx, "local")
	r.quota.mu.Lock()
	r.quota.identErr = nil
	r.quota.mu.Unlock()
	eventually(t, "retried", func() bool {
		r.quota.mu.Lock()
		defer r.quota.mu.Unlock()
		return len(r.quota.seeded) == 1
	})
	r.rt.BackfillQuotaLimitsOnce(ctx, "local")
	cancel()
	r.rt.Wait()
	if len(r.quota.seeded) != 1 {
		t.Fatal("同一台只回填一次")
	}
}

func TestTheFirstTickRunsAsSoonAsTheGenerationLoopStarts(t *testing.T) {
	e := newEnv(t, "")
	seg := &fakeSegments{}
	rt, err := NewRuntime(e.c, RuntimeDeps{
		Feed: &fakeFeed{}, Segments: seg, Timing: policy.NewRecorder(time.Now),
		Tick: time.Hour, Retry: 5 * time.Millisecond, Respawn: []time.Duration{5 * time.Millisecond},
		Panic: []time.Duration{5 * time.Millisecond}, Backfill: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	sup, err := store.GetOrInit(e.ctx, e.s)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer func() { cancel(); rt.Wait() }()
	if !rt.Spawn(ctx, sup.Generation) {
		t.Fatal("spawn")
	}
	eventually(t, "the first tick must not wait a whole period", func() bool { return len(seg.snapshot()) > 0 })
}

func TestTickScheduleDelaysAfterAMissedTickLikeTokioDelay(t *testing.T) {
	t0 := time.Unix(1000, 0)
	p := 10 * time.Second
	s := newTickSchedule(t0, p)
	if got := s.fired(t0); !got.Equal(t0.Add(p)) {
		t.Fatalf("first tick fires at start, next on the grid: %v", got)
	}
	if got := s.fired(t0.Add(p + time.Millisecond)); !got.Equal(t0.Add(2 * p)) {
		t.Fatalf("an on-time tick keeps the grid: %v", got)
	}
	late := t0.Add(2*p + 7*time.Second)
	if got := s.fired(late); !got.Equal(late.Add(p)) {
		t.Fatalf("a missed tick restarts the period from now, never bursts: %v", got)
	}
	if got := s.fired(late.Add(p)); !got.Equal(late.Add(2 * p)) {
		t.Fatalf("after a delay the new grid holds: %v", got)
	}
}
