package reconcile

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeReconciler struct {
	mu       sync.Mutex
	locked   int
	noSweep  int
	fail     int
	lost     []Lost
	inFlight int32
	overlap  atomic.Bool
	hold     chan struct{}
}

func (f *fakeReconciler) pass(sweep bool) ([]Lost, error) {
	if atomic.AddInt32(&f.inFlight, 1) > 1 {
		f.overlap.Store(true)
	}
	defer atomic.AddInt32(&f.inFlight, -1)
	f.mu.Lock()
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if sweep {
		f.locked++
	} else {
		f.noSweep++
	}
	if f.fail > 0 {
		f.fail--
		return nil, errInjected
	}
	return f.lost, nil
}

func (f *fakeReconciler) ReconcileLocked(context.Context, string) ([]Lost, error) {
	return f.pass(true)
}
func (f *fakeReconciler) ReconcileWithoutSweep(context.Context, string) ([]Lost, error) {
	return f.pass(false)
}

func (f *fakeReconciler) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.locked, f.noSweep
}

type fakeReviver struct {
	mu    sync.Mutex
	calls [][]Lost
}

func (f *fakeReviver) SpawnRevive(_ string, lost []Lost) {
	f.mu.Lock()
	f.calls = append(f.calls, lost)
	f.mu.Unlock()
}

type fakeHostState struct {
	mu        sync.Mutex
	connected map[string]bool
	gen       map[string]uint64
	session   bool
}

func newHostState() *fakeHostState {
	return &fakeHostState{connected: map[string]bool{"local": true}, gen: map[string]uint64{"local": 1}, session: true}
}

func (h *fakeHostState) HasSession(context.Context, string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session
}

func (h *fakeHostState) Connected(_ context.Context, host string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connected[host]
}

func (h *fakeHostState) Fence(_ context.Context, host string) (ports.HostFence, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g, ok := h.gen[host]
	return ports.HostFence{HostID: host, Generation: g}, ok
}

func (h *fakeHostState) IsCurrent(_ context.Context, f ports.HostFence) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gen[f.HostID] == f.Generation
}

type fakeStarter struct {
	e     *env
	mu    sync.Mutex
	fail  map[string][]error
	calls []string
	panic bool
}

func (s *fakeStarter) StartBot(_ context.Context, botID string) (string, error) {
	s.mu.Lock()
	s.calls = append(s.calls, botID)
	var err error
	if q := s.fail[botID]; len(q) > 0 {
		err, s.fail[botID] = q[0], q[1:]
	}
	p := s.panic
	s.mu.Unlock()
	if p {
		panic("boom")
	}
	id := db.NewULID()
	if err != nil {
		s.e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'exited','unknown',?)", id, botID, db.Now())
		return "", err
	}
	s.e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'running','idle',?)", id, botID, db.Now())
	return id, nil
}

type fakeBoot struct {
	mu    sync.Mutex
	order []string
}

func (b *fakeBoot) note(s string) {
	b.mu.Lock()
	b.order = append(b.order, s)
	b.mu.Unlock()
}

func (b *fakeBoot) RecoverRestartIntents(context.Context, string)  { b.note("restart") }
func (b *fakeBoot) RecoverDeleteIntents(context.Context, string)   { b.note("delete") }
func (b *fakeBoot) RecoverPromoteIntents(context.Context, string)  { b.note("promote") }
func (b *fakeBoot) RecoverRelocateIntents(context.Context, string) { b.note("relocate") }
func (b *fakeBoot) ResumeAfterBoot(context.Context, string)        { b.note("resume") }

type fakeStartup struct {
	fails atomic.Int32
	calls atomic.Int32
}

func (s *fakeStartup) Pass(context.Context) bool {
	s.calls.Add(1)
	return s.fails.Add(-1) < 0
}

type runnerEnv struct {
	*env
	r       *Runner
	rec     *fakeReconciler
	revive  *fakeReviver
	hosts   *fakeHostState
	starter *fakeStarter
	boot    *fakeBoot
	startup *fakeStartup
}

func newRunnerEnv(t *testing.T) *runnerEnv {
	t.Helper()
	e := newEnv(t)
	re := &runnerEnv{env: e, rec: &fakeReconciler{}, revive: &fakeReviver{}, hosts: newHostState(),
		starter: &fakeStarter{e: e, fail: map[string][]error{}}, boot: &fakeBoot{}, startup: &fakeStartup{}}
	r, err := NewRunner(RunnerDeps{Store: e.store, Reconciler: re.rec, Reviver: re.revive, Hosts: re.hosts, Starter: re.starter, Boot: re.boot, Startup: re.startup})
	if err != nil {
		t.Fatal(err)
	}
	r.deferredDelay, r.immediateGap = 50*time.Millisecond, 50*time.Millisecond
	r.retryDelay = func(int) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(r.Close)
	re.r = r
	return re
}

func (re *runnerEnv) autostartBot(name, kind string) string {
	b := re.bot(name, kind, "p-local")
	re.exec("UPDATE bots SET autostart=1 WHERE id=?", b)
	return b
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestD3b2AutostartSkipsAPIAndProcessesCLIWithReadFailureClosed(t *testing.T) {
	re := newRunnerEnv(t)
	api := re.autostartBot("d3b2-auto-api", "claude-api")
	cli := re.autostartBot("d3b2-auto-cli", "claude")
	gone := re.autostartBot("d3b2-auto-gone", "claude")
	re.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), gone)
	var owed map[string]int64
	if !re.r.autostartPass(context.Background(), "local", &owed, db.Now()) {
		t.Fatal("first pass completes")
	}
	if re.activeRunID(api) != "" || re.activeRunID(cli) == "" || re.activeRunID(gone) != "" {
		t.Fatal("api skipped, cli started, deleted ignored")
	}
	re.hide("bots")
	ok := re.r.autostartPass(context.Background(), "local", &owed, db.Now())
	re.unhide("bots")
	if ok {
		t.Fatal("an unreadable bot list is not a completed pass")
	}
	if re.activeRunID(api) != "" {
		t.Fatal("api still not started")
	}
}

func TestAnUpstreamStartFailureOnAConnectedHostIsOwedAndRetried(t *testing.T) {
	re := newRunnerEnv(t)
	a := re.autostartBot("autostart-owed-a", "claude")
	b := re.autostartBot("autostart-owed-b", "claude")
	re.starter.fail[a] = []error{&ports.LcError{Kind: ports.LcUpstream, Message: "herdr refused"}}
	claim, ok := re.r.beginClaim("local")
	if !ok {
		t.Fatal("fresh claim")
	}
	var owed map[string]int64
	if re.r.autostartPass(context.Background(), "local", &owed, claim.since) {
		t.Fatal("one bot failed: not done")
	}
	if len(owed) != 1 || owed[a] != 1 {
		t.Fatalf("only the failed bot is owed, with its own failed run counted: %v", owed)
	}
	if re.activeRunID(a) != "" || re.activeRunID(b) == "" {
		t.Fatal("the other started")
	}
	if re.r.AutostartStatus("local") != AutostartInProgress {
		t.Fatal("claim not completed")
	}
	if !re.r.autostartPass(context.Background(), "local", &owed, claim.since) || re.activeRunID(a) == "" {
		t.Fatal("the retry starts it; its own failed run is not someone else's touch")
	}
	claim.complete()
	if re.r.AutostartStatus("local") != AutostartDone {
		t.Fatal(re.r.AutostartStatus("local"))
	}
}

func TestAutostartLeavesBotsAloneWhenSomeoneElseTouchedThem(t *testing.T) {
	re := newRunnerEnv(t)
	since := db.Now()
	touched := re.autostartBot("touched", "claude")
	re.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('user-run', ?, 'stopped', 'idle', ?)", touched, db.Now())
	far := re.autostartBot("far", "claude")
	re.exec("UPDATE bots SET project_id='p-far' WHERE id=?", far)
	off := re.bot("off", "claude", "p-local")
	var owed map[string]int64
	if !re.r.autostartPass(context.Background(), "local", &owed, since) {
		t.Fatal("pass completes")
	}
	if len(re.starter.calls) != 0 {
		t.Fatalf("nothing to start: %v %s", re.starter.calls, off)
	}
}

func TestAutostartOwesBotsWhenTheHostIsGoneOrDisconnected(t *testing.T) {
	re := newRunnerEnv(t)
	b := re.autostartBot("waiting", "claude")
	re.hosts.connected["local"] = false
	var owed map[string]int64
	if re.r.autostartPass(context.Background(), "local", &owed, db.Now()) || len(owed) != 1 {
		t.Fatalf("disconnected host owes the bot: %v", owed)
	}
	re.hosts.connected["local"] = true
	re.hosts.gen = map[string]uint64{}
	if re.r.autostartPass(context.Background(), "local", &owed, db.Now()) || owed[b] != 0 {
		t.Fatalf("a gone host owes the bot: %v", owed)
	}
}

func TestANonRetryableStartFailureIsFinal(t *testing.T) {
	re := newRunnerEnv(t)
	b := re.autostartBot("bad-identity", "claude")
	re.starter.fail[b] = []error{&ports.LcError{Kind: ports.LcBad, Message: "identity is not known"}}
	var owed map[string]int64
	if !re.r.autostartPass(context.Background(), "local", &owed, db.Now()) {
		t.Fatal("a non-retryable failure is not owed")
	}
}

func TestAStartThatLosesItsHostIsOwedWithItsOwnRuns(t *testing.T) {
	re := newRunnerEnv(t)
	b := re.autostartBot("lost-host", "claude")
	re.starter.fail[b] = []error{errors.New("connection reset")}
	re.r.deps.Hosts = &switchingHosts{fakeHostState: re.hosts}
	var owed map[string]int64
	if re.r.autostartPass(context.Background(), "local", &owed, db.Now()) || owed[b] != 1 {
		t.Fatalf("a start that loses its host authority is owed with its own failed run: %v", owed)
	}
}

type switchingHosts struct {
	*fakeHostState
}

func (s *switchingHosts) IsCurrent(context.Context, ports.HostFence) bool { return false }

func TestAPanickingStartIsOwed(t *testing.T) {
	re := newRunnerEnv(t)
	b := re.autostartBot("panics", "claude")
	re.starter.panic = true
	var owed map[string]int64
	if re.r.autostartPass(context.Background(), "local", &owed, db.Now()) {
		t.Fatal("a panicking start is owed")
	}
	if _, ok := owed[b]; !ok {
		t.Fatal(owed)
	}
}

func TestAutostartAfterReconcileRunsRecoveryFirstAndOnlyOncePerHost(t *testing.T) {
	re := newRunnerEnv(t)
	b := re.autostartBot("once", "claude")
	ctx := context.Background()
	if re.r.AutostartAfterReconcile(ctx, "local", false) || len(re.boot.order) != 0 {
		t.Fatal("a failed reconcile skips everything")
	}
	if !re.r.AutostartAfterReconcile(ctx, "local", true) {
		t.Fatal("first run")
	}
	if !reflect.DeepEqual(re.boot.order, []string{"restart", "delete", "promote", "relocate", "resume"}) {
		t.Fatal(re.boot.order)
	}
	if re.activeRunID(b) == "" || re.r.AutostartStatus("local") != AutostartDone {
		t.Fatal("started and done")
	}
	re.exec("UPDATE runs SET state='stopped' WHERE bot_id=?", b)
	if re.r.AutostartAfterReconcile(ctx, "local", true) || re.activeRunID(b) != "" {
		t.Fatal("a second connect must not restart stopped bots")
	}
	if !reflect.DeepEqual(re.boot.order[5:], []string{"restart", "delete", "promote", "relocate"}) {
		t.Fatal(re.boot.order)
	}
}

func TestAutostartCatchesUpInTheBackground(t *testing.T) {
	re := newRunnerEnv(t)
	b := re.autostartBot("late", "claude")
	re.starter.fail[b] = []error{&ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"reason": "busy"}}, &ports.LcError{Kind: ports.LcUpstream, Message: "again"}}
	if !re.r.AutostartAfterReconcile(context.Background(), "local", true) {
		t.Fatal("ran")
	}
	eventually(t, "autostart caught up", func() bool { return re.r.AutostartStatus("local") == AutostartDone })
	if re.activeRunID(b) == "" {
		t.Fatal("started")
	}
}

func TestACancelledAutostartRetryGivesTheClaimBack(t *testing.T) {
	re := newRunnerEnv(t)
	b := re.autostartBot("never", "claude")
	re.r.retryDelay = func(int) time.Duration { return time.Hour }
	re.starter.fail[b] = []error{&ports.LcError{Kind: ports.LcUpstream, Message: "down"}}
	re.r.AutostartAfterReconcile(context.Background(), "local", true)
	if re.r.AutostartStatus("local") != AutostartInProgress {
		t.Fatal("in progress")
	}
	re.r.Close()
	if re.r.AutostartStatus("local") != AutostartNotRun {
		t.Fatal("a cancelled retry releases the in-progress claim")
	}
}

func TestAnImmediatePassInsideTheGapIsSkipped(t *testing.T) {
	re := newRunnerEnv(t)
	re.r.immediateGap = time.Hour
	re.r.mu.Lock()
	re.r.last["local"] = time.Now()
	re.r.mu.Unlock()
	ran, err := re.r.ReconcileHostThrottled(context.Background(), "local")
	if err != nil || ran {
		t.Fatal(ran, err)
	}
	re.r.mu.Lock()
	_, queued := re.r.queued["local"]
	re.r.mu.Unlock()
	if !queued {
		t.Fatal("a skipped pass queues one for after the gap")
	}
}

func TestAnImmediatePassAfterTheGapRuns(t *testing.T) {
	re := newRunnerEnv(t)
	re.rec.lost = []Lost{{BotID: "b", RunID: "r"}}
	re.r.mu.Lock()
	re.r.last["local"] = time.Now().Add(-2 * re.r.immediateGap)
	re.r.mu.Unlock()
	ran, err := re.r.ReconcileHostThrottled(context.Background(), "local")
	if err != nil || !ran {
		t.Fatal(ran, err)
	}
	if locked, _ := re.rec.counts(); locked != 1 || len(re.revive.calls) != 1 || re.revive.calls[0][0].RunID != "r" {
		t.Fatal("ran and revived")
	}
}

func TestAQueuedImmediatePassRunsOnceAfterTheGap(t *testing.T) {
	re := newRunnerEnv(t)
	re.r.mu.Lock()
	re.r.last["local"] = time.Now()
	re.r.mu.Unlock()
	for range 3 {
		re.r.RequestImmediatePass("local")
	}
	eventually(t, "queued pass ran", func() bool { l, _ := re.rec.counts(); return l == 1 })
	time.Sleep(150 * time.Millisecond)
	if l, _ := re.rec.counts(); l != 1 {
		t.Fatal(l)
	}
}

func TestAFailedImmediatePassFallsBackToADeferredPass(t *testing.T) {
	re := newRunnerEnv(t)
	re.rec.fail = 1
	re.r.RequestImmediatePass("local")
	eventually(t, "deferred pass after the failure", func() bool { l, _ := re.rec.counts(); return l == 2 })
}

func TestADeferredPassRetriesWhileTheHostIsConnected(t *testing.T) {
	re := newRunnerEnv(t)
	re.rec.fail = 2
	re.r.ScheduleDeferredPass("local")
	re.r.ScheduleDeferredPass("local")
	eventually(t, "third deferred pass", func() bool { l, _ := re.rec.counts(); return l == 3 })
	time.Sleep(150 * time.Millisecond)
	if l, _ := re.rec.counts(); l != 3 {
		t.Fatal("deduplicated and stopped after success", l)
	}
}

func TestADeferredPassStopsWhenTheHostIsDisconnected(t *testing.T) {
	re := newRunnerEnv(t)
	re.rec.fail = 5
	re.hosts.mu.Lock()
	re.hosts.connected["local"] = false
	re.hosts.mu.Unlock()
	re.r.ScheduleDeferredPass("local")
	eventually(t, "one pass", func() bool { l, _ := re.rec.counts(); return l == 1 })
	time.Sleep(150 * time.Millisecond)
	if l, _ := re.rec.counts(); l != 1 {
		t.Fatal(l)
	}
}

func TestARecheckPassJoinsAPassThatStartedAfterTheAsk(t *testing.T) {
	re := newRunnerEnv(t)
	ctx := context.Background()
	if err := re.r.ReconcileHostForRecheck(ctx, "local"); err != nil {
		t.Fatal(err)
	}
	if l, n := re.rec.counts(); l != 0 || n != 1 {
		t.Fatal("recheck runs without the sweep", l, n)
	}
	start := time.Now()
	if err := re.r.ReconcileHostForRecheck(ctx, "local"); err != nil {
		t.Fatal(err)
	}
	if _, n := re.rec.counts(); n != 2 || time.Since(start) < 40*time.Millisecond {
		t.Fatal("a recheck inside the gap waits for it", n)
	}
	hold := make(chan struct{})
	re.rec.mu.Lock()
	re.rec.hold = hold
	re.rec.mu.Unlock()
	re.r.mu.Lock()
	re.r.last["local"] = time.Now().Add(-time.Hour)
	re.r.mu.Unlock()
	first := make(chan error, 1)
	go func() { _, err := re.r.ReconcileHostThrottled(ctx, "local"); first <- err }()
	eventually(t, "first pass holds the host lock", func() bool { return atomic.LoadInt32(&re.rec.inFlight) == 1 })
	asked := make(chan error, 1)
	go func() { asked <- re.r.ReconcileHostForRecheck(ctx, "local") }()
	time.Sleep(20 * time.Millisecond)
	re.rec.mu.Lock()
	re.rec.hold = nil
	re.rec.mu.Unlock()
	close(hold)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
	if re.rec.overlap.Load() {
		t.Fatal("passes on one host must not overlap")
	}
}

func TestPassesOnOneHostNeverOverlap(t *testing.T) {
	re := newRunnerEnv(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() { defer wg.Done(); _ = re.r.ReconcileHost(context.Background(), "local") }()
		go func() { defer wg.Done(); _ = re.r.ReconcileHostForRecheck(context.Background(), "local") }()
	}
	wg.Wait()
	if re.rec.overlap.Load() {
		t.Fatal("overlap")
	}
}

func TestRearmProgressRetriesUntilItCatchesUp(t *testing.T) {
	re := newRunnerEnv(t)
	re.r.RearmProgress(context.Background())
	if re.startup.calls.Load() != 1 {
		t.Fatal("one pass when nothing is owed")
	}
	re.startup.fails.Store(3)
	re.r.RearmProgress(context.Background())
	eventually(t, "caught up", func() bool { return re.startup.calls.Load() == 5 })
}

func TestAZeroOrIncompleteRunnerFailsClosed(t *testing.T) {
	t.Parallel()
	var z *Runner
	if err := z.ReconcileHost(context.Background(), "local"); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	var zv Runner
	if _, err := zv.ReconcileHostThrottled(context.Background(), "local"); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if err := zv.ReconcileHostForRecheck(context.Background(), "local"); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if zv.AutostartAfterReconcile(context.Background(), "local", true) || zv.AutostartStatus("local") != AutostartNotRun {
		t.Fatal("zero runner must not autostart")
	}
	zv.RequestImmediatePass("local")
	zv.ScheduleDeferredPass("local")
	zv.RearmProgress(context.Background())
	zv.Close()
	if _, err := NewRunner(RunnerDeps{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
}

func TestCloseJoinsPendingPasses(t *testing.T) {
	re := newRunnerEnv(t)
	re.r.deferredDelay = time.Hour
	re.r.ScheduleDeferredPass("local")
	re.r.mu.Lock()
	re.r.last["local"] = time.Now()
	re.r.mu.Unlock()
	re.r.immediateGap = time.Hour
	re.r.RequestImmediatePass("local")
	done := make(chan struct{})
	go func() { re.r.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close must cancel and join pending passes")
	}
	if l, _ := re.rec.counts(); l != 0 {
		t.Fatal("cancelled passes must not run")
	}
	re.r.ScheduleDeferredPass("local")
	re.r.mu.Lock()
	n := len(re.r.deferred)
	re.r.mu.Unlock()
	if n != 0 {
		t.Fatal("a closed runner leaves no pending marker")
	}
}
