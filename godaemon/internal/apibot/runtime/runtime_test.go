package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p','2026-01-01T00:00:00.000Z');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b','p','bot','claude-api','fake','2026-01-01T00:00:00.000Z');
INSERT INTO runs(id,bot_id,state,started_at) VALUES('r','b','running','2026-01-01T00:00:00.000Z');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c','b','2026-01-01T00:00:00.000Z');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t','c','r','web','in_flight','ok','2026-01-01T00:00:00.000Z');
`

type rig struct {
	t        *testing.T
	rt       *Runtime
	store    *db.CoreStore
	shutdown context.CancelFunc
}

func newRig(t *testing.T, mutate func(*Config)) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	gate := NewStartupGate()
	gate.state.Store(gateReady)
	cfg := Config{Shutdown: ctx, Gate: gate, ShutdownJoinTimeout: 300 * time.Millisecond}
	if mutate != nil {
		mutate(&cfg)
	}
	if cfg.Store == nil {
		cfg.Store, _ = testdb.ShadowStore(t, seed)
	}
	return &rig{t: t, rt: New(cfg), store: cfg.Store, shutdown: cancel}
}

func (g *rig) exec(query string, args ...any) {
	g.t.Helper()
	ctx := db.WithWriteTxBudget(context.Background(), 0)
	err := g.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, query, args...)
		return err
	})
	if err != nil {
		g.t.Fatal(err)
	}
}

var key = FullKey{BotID: "b", RunID: "r", TurnID: "t"}

func (g *rig) install(spec RunSpec) Installed {
	g.t.Helper()
	if spec.Key == (FullKey{}) {
		spec.Key = key
	}
	in, err := g.rt.Install(spec)
	if err != nil {
		g.t.Fatal(err)
	}
	return in
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func blocking(release <-chan struct{}, out core.TurnOutcome) func(context.Context) (core.TurnOutcome, error) {
	return func(ctx context.Context) (core.TurnOutcome, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return core.TurnCancelled(), nil
		}
		return out, nil
	}
}

func TestGatesSerializePerKeyAndCleanUpAfterThemselves(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	ctx := context.Background()
	first, err := g.rt.BotGate(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	other, err := g.rt.BotGate(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	other()
	var order []string
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		rel, _ := g.rt.BotGate(ctx, "b")
		mu.Lock()
		order = append(order, "second")
		mu.Unlock()
		rel()
		close(done)
	}()
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	order = append(order, "first")
	mu.Unlock()
	first()
	first()
	<-done
	if len(order) != 2 || order[0] != "first" {
		t.Fatalf("%v", order)
	}
	if bots, runs := g.rt.gateCounts(); bots != 0 || runs != 0 {
		t.Fatalf("gates leaked: %d %d", bots, runs)
	}
}

func TestAGateWaiterThatIsCancelledReleasesItsReference(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	hold, _ := g.rt.AdmissionGate(context.Background(), RunKey{"b", "r"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := g.rt.AdmissionGate(ctx, RunKey{"b", "r"}); err == nil {
		t.Fatal("expected cancellation")
	}
	hold()
	if _, runs := g.rt.gateCounts(); runs != 0 {
		t.Fatalf("runs %d", runs)
	}
}

func TestStopProofRefusesUntilTheStartupGateIsReady(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(c *Config) { c.Gate = NewStartupGate() })
	if _, err := g.rt.StopProof(context.Background(), RunKey{"b", "r"}); !errors.Is(err, stop.APIUpstream) {
		t.Fatalf("%v", err)
	}
}

func TestStopProofNeedsAStoppingRunWithNoInFlightTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	ctx := context.Background()
	if _, err := g.rt.StopProof(ctx, RunKey{"b", "r"}); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("running run: %v", err)
	}
	if _, err := g.rt.StopProof(ctx, RunKey{"b", "missing"}); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("missing run: %v", err)
	}
	if _, err := g.rt.StopProof(ctx, RunKey{"other", "r"}); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("wrong bot: %v", err)
	}
	g.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	if _, err := g.rt.StopProof(ctx, RunKey{"b", "r"}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("in flight: %v", err)
	}
	g.exec("UPDATE turns SET status='failed' WHERE id='t'")
	proof, err := g.rt.StopProof(ctx, RunKey{"b", "r"})
	if err != nil || !proof.Evidence.NoLiveRunner {
		t.Fatalf("%+v %v", proof, err)
	}
}

func TestStopProofJoinsALiveRunnerAndReportsItsCompletion(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	g.exec("UPDATE turns SET status='failed' WHERE id='t'")
	g.install(RunSpec{Task: func(ctx context.Context) (core.TurnOutcome, error) {
		<-ctx.Done()
		return core.TurnFailed("x"), nil
	}})
	proof, err := g.rt.StopProof(context.Background(), RunKey{"b", "r"})
	if err != nil || proof.Evidence.NoLiveRunner || proof.Evidence.TurnID != "t" || proof.Evidence.Completion != CompletionFailed {
		t.Fatalf("%+v %v", proof, err)
	}
}

func TestStopProofIsUnconfirmedWhenTheRunnerWillNotJoin(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	g.exec("UPDATE turns SET status='failed' WHERE id='t'")
	release := make(chan struct{})
	defer close(release)
	g.install(RunSpec{Task: func(context.Context) (core.TurnOutcome, error) {
		<-release
		return core.TurnCompleted(), nil
	}})
	if _, err := g.rt.StopProof(context.Background(), RunKey{"b", "r"}); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("%v", err)
	}
}

func TestCancelAndJoinNeedsTheStoppingRunAndTheLiveControl(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	ctx := context.Background()
	if _, err := g.rt.CancelAndJoin(ctx, key); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("no control: %v", err)
	}
	g.install(RunSpec{Task: blocking(nil, core.TurnCompleted())})
	if _, err := g.rt.CancelAndJoin(ctx, FullKey{"b", "r", "other"}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("other turn of the same run: %v", err)
	}
	if _, err := g.rt.CancelAndJoin(ctx, key); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("run not stopping: %v", err)
	}
	g.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	got, err := g.rt.CancelAndJoin(ctx, key)
	if err != nil || got != CompletionCancelled {
		t.Fatalf("%v %v", got, err)
	}
}

func TestInterruptTurnRecordsAFailureReasonSlotAndWaitsForTheSettlement(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.install(RunSpec{Task: func(ctx context.Context) (core.TurnOutcome, error) {
		<-ctx.Done()
		if g.rt.ClearUserInterrupt(key) {
			return core.TurnFailed("user_interrupted"), nil
		}
		return core.TurnCancelled(), nil
	}})
	go func() {
		time.Sleep(60 * time.Millisecond)
		g.exec("UPDATE turns SET status='failed' WHERE id='t'")
	}()
	got, err := g.rt.InterruptTurn(context.Background(), key)
	if err != nil || got != CompletionFailed {
		t.Fatalf("%v %v", got, err)
	}
	if g.rt.UserInterrupted(key) {
		t.Fatal("interrupt flag must be cleared")
	}
}

func TestInterruptTurnRefusesAnUnknownOrFinishedTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	if _, err := g.rt.InterruptTurn(context.Background(), key); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("%v", err)
	}
	in := g.install(RunSpec{Task: func(context.Context) (core.TurnOutcome, error) { return core.TurnCompleted(), nil }})
	if _, err := in.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := g.rt.InterruptTurn(context.Background(), key); !errors.Is(err, stop.APIIdentityMismatch) {
		t.Fatalf("%v", err)
	}
}

func TestLiveFollowsTheJoinStateAndHasLiveTurnFollowsTheOwner(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	ctx := context.Background()
	release := make(chan struct{})
	g.install(RunSpec{Task: blocking(release, core.TurnCompleted())})
	if !g.rt.Live(ctx, key) || !g.rt.HasLiveTurn("b") {
		t.Fatal("a running turn is live")
	}
	close(release)
	waitFor(t, "owner exit", func() bool { return !g.rt.HasLiveTurn("b") })
	if g.rt.Live(ctx, key) {
		t.Fatal("a joined turn is not live")
	}
	if g.rt.HasLiveTurn("someone-else") {
		t.Fatal("other bots are not live")
	}
}

func TestShutdownCancelsTheRunnerAndAnUnjoinedRunnerStaysTimedOut(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	release := make(chan struct{})
	defer close(release)
	in := g.install(RunSpec{Task: func(context.Context) (core.TurnOutcome, error) {
		<-release
		return core.TurnCompleted(), nil
	}})
	g.shutdown()
	if _, err := in.Wait(context.Background()); !errors.Is(err, stop.APIUnconfirmed) {
		t.Fatalf("%v", err)
	}
	if !g.rt.Live(context.Background(), key) {
		t.Fatal("a timed-out join is still live")
	}
}

func TestOnJoinedProofIsRetainedOnlyForACleanJoinAndNeverAfterShutdown(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	proof := &Finalized{Revision: 3}
	in := g.install(RunSpec{
		Task:     func(context.Context) (core.TurnOutcome, error) { return core.TurnCompleted(), nil },
		OnJoined: func(Completion) *Finalized { return proof },
	})
	_, _ = in.Wait(context.Background())
	waitFor(t, "owner exit", func() bool { return !g.rt.HasLiveTurn("b") })
	prior, err := g.rt.PriorFor(FullKey{"b", "r", "t2"})
	if err != nil || prior == nil || prior.Proof != proof {
		t.Fatalf("%v %v", prior, err)
	}
	cancelled := newRig(t, nil)
	in = cancelled.install(RunSpec{
		Task:     func(context.Context) (core.TurnOutcome, error) { return core.TurnCancelled(), nil },
		OnJoined: func(Completion) *Finalized { return proof },
	})
	_, _ = in.Wait(context.Background())
	waitFor(t, "owner exit", func() bool { return !cancelled.rt.HasLiveTurn("b") })
	if _, err := cancelled.rt.PriorFor(FullKey{"b", "r", "t2"}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("a cancelled prior must stay busy: %v", err)
	}
}

func TestAPanickingOwnerStillExitsAndPublishesNoProof(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	in := g.install(RunSpec{
		Task:     func(context.Context) (core.TurnOutcome, error) { return core.TurnCompleted(), nil },
		OnJoined: func(Completion) *Finalized { panic("boom") },
	})
	_, _ = in.Wait(context.Background())
	waitFor(t, "owner exit", func() bool { return !g.rt.HasLiveTurn("b") })
	if _, err := g.rt.PriorFor(FullKey{"b", "r", "t2"}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("%v", err)
	}
}

func TestAPanickingRunnerJoinsAsUnconfirmed(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	in := g.install(RunSpec{Task: func(context.Context) (core.TurnOutcome, error) { panic("boom") }})
	state, err := in.Wait(context.Background())
	if err != nil || state.JoinedOK() || state.err != JoinUnconfirmed {
		t.Fatalf("%+v %v", state, err)
	}
}

func TestInstallRefusesASecondRunnerForTheSameRunAndAStaleSameRunPrior(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	release := make(chan struct{})
	g.install(RunSpec{Task: blocking(release, core.TurnCompleted())})
	if _, err := g.rt.Install(RunSpec{Key: FullKey{"b", "r", "t2"}, Task: blocking(nil, core.TurnCompleted())}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("%v", err)
	}
	close(release)
	waitFor(t, "owner exit", func() bool { return !g.rt.HasLiveTurn("b") })
	stale := &PriorRef{Key: key, identity: &tag{}}
	if _, err := g.rt.Install(RunSpec{Key: FullKey{"b", "r", "t2"}, Prior: stale, Task: blocking(nil, core.TurnCompleted())}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("a prior whose control identity changed: %v", err)
	}
}

func TestASameRunSecondTurnReplacesTheFinalizedPriorControl(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	in := g.install(RunSpec{
		Task:     func(context.Context) (core.TurnOutcome, error) { return core.TurnCompleted(), nil },
		OnJoined: func(Completion) *Finalized { return &Finalized{} },
	})
	_, _ = in.Wait(context.Background())
	waitFor(t, "owner exit", func() bool { return !g.rt.HasLiveTurn("b") })
	next := FullKey{"b", "r", "t2"}
	prior, err := g.rt.PriorFor(next)
	if err != nil || prior == nil {
		t.Fatalf("%v %v", prior, err)
	}
	second, err := g.rt.Install(RunSpec{Key: next, Prior: prior, Task: blocking(nil, core.TurnCompleted())})
	if err != nil {
		t.Fatal(err)
	}
	if g.rt.ControlCount() != 1 {
		t.Fatalf("controls %d", g.rt.ControlCount())
	}
	second.Cancel()
	if _, err := g.rt.PriorFor(key); !errors.Is(err, stop.APIBusy) && err != nil {
		t.Fatalf("%v", err)
	}
}

func TestNativeStartGuardIsBusyWhileAnOwnerIsLive(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	ctx := context.Background()
	guard, err := g.rt.NativeStartGuard(ctx, RunKey{"b", "r"})
	if err != nil {
		t.Fatal(err)
	}
	guard.Release()
	release := make(chan struct{})
	g.install(RunSpec{Task: blocking(release, core.TurnCompleted())})
	if _, err := g.rt.NativeStartGuard(ctx, RunKey{"b", "r2"}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("%v", err)
	}
	close(release)
	waitFor(t, "owner exit", func() bool { return !g.rt.HasLiveTurn("b") })
	guard, err = g.rt.NativeStartGuard(ctx, RunKey{"b", "r2"})
	if err != nil {
		t.Fatal(err)
	}
	guard.Release()
	if bots, runs := g.rt.gateCounts(); bots != 0 || runs != 0 {
		t.Fatalf("gates leaked %d %d", bots, runs)
	}
}

func TestRetentionGuardPrunesTerminalControlsAndRefusesLiveOnes(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	ctx := context.Background()
	release := make(chan struct{})
	in := g.install(RunSpec{Task: blocking(release, core.TurnCompleted())})
	if _, err := g.rt.RetentionGuard(ctx, RunKey{"b", "r"}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("%v", err)
	}
	close(release)
	_, _ = in.Wait(ctx)
	waitFor(t, "owner exit", func() bool { return !g.rt.HasLiveTurn("b") })
	if _, err := g.rt.RetentionGuard(ctx, RunKey{"b", "r"}); !errors.Is(err, stop.APIBusy) {
		t.Fatalf("a joined control of a still-running run is kept: %v", err)
	}
	g.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	g.exec("UPDATE turns SET status='completed' WHERE id='t'")
	guard, err := g.rt.RetentionGuard(ctx, RunKey{"b", "r"})
	if err != nil {
		t.Fatal(err)
	}
	guard.Release()
	if g.rt.ControlCount() != 0 {
		t.Fatal("the terminal control must be pruned")
	}
}

func retireCandidate() RetireCandidate {
	run, turn := "r", "t"
	return RetireCandidate{BotID: "b", SessionID: "s", RunID: &run, TurnID: &turn, Generation: 1, Revision: 4}
}

func cursorOf() SessionCursor {
	return SessionCursor{Identity: core.AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}, Revision: 4}
}

func TestExplicitRetireQuarantinesThenFinishesRemovingTheCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.rt.PutSessionCursor(cursorOf())
	guard, err := g.rt.ExplicitRetireGuard(context.Background(), retireCandidate())
	if err != nil {
		t.Fatal(err)
	}
	token := g.rt.BeginExplicitRetire(guard)
	if token == nil || !g.rt.ExplicitRetireQuarantined("b") || g.rt.BeginExplicitRetire(guard) != nil {
		t.Fatal("exactly one operation may hold the quarantine")
	}
	if g.rt.ClearExplicitRetire(guard, &tag{}) {
		t.Fatal("a replaced token must not clear the quarantine")
	}
	if !g.rt.FinishExplicitRetire(guard, token) {
		t.Fatal("finish")
	}
	if _, ok := g.rt.SessionCursorOf("b"); ok || g.rt.ExplicitRetireQuarantined("b") {
		t.Fatal("cursor and quarantine must be gone")
	}
	guard.Release()
}

func TestExplicitRetireClearRestoresTheBotWithoutTouchingTheCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.rt.PutSessionCursor(cursorOf())
	guard, err := g.rt.ExplicitRetireGuard(context.Background(), retireCandidate())
	if err != nil {
		t.Fatal(err)
	}
	token := g.rt.BeginExplicitRetire(guard)
	if !g.rt.ClearExplicitRetire(guard, token) || g.rt.ExplicitRetireQuarantined("b") {
		t.Fatal("clear")
	}
	if _, ok := g.rt.SessionCursorOf("b"); !ok {
		t.Fatal("the cursor must survive a clear")
	}
	guard.Release()
}

func TestExplicitRetireFinishFailsWhenTheCursorMovedUnderIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.rt.PutSessionCursor(cursorOf())
	guard, _ := g.rt.ExplicitRetireGuard(context.Background(), retireCandidate())
	token := g.rt.BeginExplicitRetire(guard)
	moved := cursorOf()
	moved.Revision = 9
	g.rt.PutSessionCursor(moved)
	if g.rt.FinishExplicitRetire(guard, token) || !g.rt.ExplicitRetireQuarantined("b") {
		t.Fatal("a moved cursor keeps the quarantine")
	}
	guard.Release()
}

func TestExplicitRetireGuardChecksTheCursorIdentityAndTheCandidate(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	if _, err := g.rt.ExplicitRetireGuard(context.Background(), RetireCandidate{BotID: "b"}); !errors.Is(err, RetireUnresolved) {
		t.Fatalf("%v", err)
	}
	g.rt.PutSessionCursor(cursorOf())
	c := retireCandidate()
	c.Revision = 99
	if _, err := g.rt.ExplicitRetireGuard(context.Background(), c); !errors.Is(err, RetireUnconfirmed) {
		t.Fatalf("%v", err)
	}
	if bots, runs := g.rt.gateCounts(); bots != 0 || runs != 0 {
		t.Fatalf("gates leaked %d %d", bots, runs)
	}
}

func TestExplicitRetireWaitsForTheOwnerToExitAndRefusesALiveRegistrySlot(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	release := make(chan struct{})
	g.install(RunSpec{Task: blocking(release, core.TurnCompleted()), OnJoined: func(Completion) *Finalized {
		time.Sleep(60 * time.Millisecond)
		return nil
	}})
	close(release)
	start := time.Now()
	guard, err := g.rt.ExplicitRetireGuard(context.Background(), retireCandidate())
	if err != nil {
		t.Fatal(err)
	}
	guard.Release()
	if time.Since(start) < 40*time.Millisecond {
		t.Fatal("must wait for the owner to exit")
	}
	live := make(chan struct{})
	defer close(live)
	other := newRig(t, nil)
	other.install(RunSpec{Task: blocking(live, core.TurnCompleted())})
	other.shutdown()
	if _, err := other.rt.ExplicitRetireGuard(context.Background(), retireCandidate()); !errors.Is(err, RetireBusy) {
		t.Fatalf("%v", err)
	}
}

func TestSessionCursorPublishNeedsTheExpectedCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	id := cursorOf().Identity
	if !g.rt.PublishSessionCursor(nil, id, 1) {
		t.Fatal("first publish")
	}
	if g.rt.PublishSessionCursor(nil, id, 2) {
		t.Fatal("a stale expectation must lose")
	}
	cur, _ := g.rt.SessionCursorOf("b")
	if !g.rt.PublishSessionCursor(&cur, id, 2) {
		t.Fatal("exact expectation")
	}
	g.rt.RemoveSessionCursor("b", "other-session")
	if _, ok := g.rt.SessionCursorOf("b"); !ok {
		t.Fatal("a different session id must not remove the cursor")
	}
	g.rt.RemoveSessionCursor("b", "s")
	if _, ok := g.rt.SessionCursorOf("b"); ok {
		t.Fatal("remove")
	}
}

func TestStartupGuardIsOnlyForTheBootWindowAndIsExclusivePerRun(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	id := cursorOf().Identity
	if _, err := g.rt.StartupGuard(context.Background(), func() bool { return true }, id); !errors.Is(err, StartupNotStartup) {
		t.Fatalf("%v", err)
	}
	guard, err := g.rt.StartupGuard(context.Background(), func() bool { return false }, id)
	if err != nil {
		t.Fatal(err)
	}
	if !g.rt.StartupGuardMatches(false, id, guard) || g.rt.StartupGuardMatches(true, id, guard) {
		t.Fatal("matches")
	}
	g.rt.SetDependenciesInstalled(true)
	if g.rt.StartupGuardMatches(false, id, guard) {
		t.Fatal("installed dependencies end the boot window")
	}
	guard.Release()
	if _, err := g.rt.StartupGuard(context.Background(), func() bool { return false }, id); !errors.Is(err, StartupNotStartup) {
		t.Fatalf("%v", err)
	}
}

func TestStartupCursorInstallAndRollback(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	c := cursorOf()
	installed, already := g.rt.InstallStartupCursor(nil, c.Identity, c.Revision)
	if !installed || already {
		t.Fatal("first install")
	}
	if installed, _ := g.rt.InstallStartupCursor(nil, c.Identity, c.Revision); installed {
		t.Fatal("a stale expectation")
	}
	g.rt.UninstallStartupCursor(c.Identity, c.Revision+1)
	if _, ok := g.rt.SessionCursorOf("b"); !ok {
		t.Fatal("a different revision must not be removed")
	}
	g.rt.UninstallStartupCursor(c.Identity, c.Revision)
	if _, ok := g.rt.SessionCursorOf("b"); ok {
		t.Fatal("uninstall")
	}
}

type fakeSteps struct {
	ready, down bool
	has         bool
	hasErr      error
	recover     string
	prune       string
	calls       atomic.Int32
}

func (f *fakeSteps) StartupReady() bool { return f.ready }
func (f *fakeSteps) ShuttingDown() bool { return f.down }
func (f *fakeSteps) HasAPIBots(context.Context) (bool, error) {
	return f.has, f.hasErr
}
func (f *fakeSteps) RecoverAll(context.Context) string { f.calls.Add(1); return f.recover }
func (f *fakeSteps) Prune(context.Context) string      { return f.prune }

func TestStartupBarrier(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		steps *fakeSteps
		ready bool
	}{
		{"no api bots", &fakeSteps{}, true},
		{"recovered and pruned", &fakeSteps{has: true}, true},
		{"recovery fails", &fakeSteps{has: true, recover: "api_startup_storage"}, false},
		{"prune fails", &fakeSteps{has: true, prune: "api_startup_storage"}, false},
		{"storage error", &fakeSteps{hasErr: errors.New("x")}, false},
		{"not exclusive", &fakeSteps{ready: true}, false},
		{"shutting down", &fakeSteps{down: true}, false},
	}
	for _, c := range cases {
		gate := NewStartupGate()
		gate.Barrier(context.Background(), c.steps)
		if gate.Ready() != c.ready {
			t.Errorf("%s: ready=%v", c.name, gate.Ready())
		}
		gate.Barrier(context.Background(), &fakeSteps{has: true})
		if gate.Ready() != c.ready {
			t.Errorf("%s: the barrier must run once", c.name)
		}
	}
}

func TestStartupBarrierRecoversOnlyWhenThereAreAPIBots(t *testing.T) {
	t.Parallel()
	none, some := &fakeSteps{}, &fakeSteps{has: true}
	NewStartupGate().Barrier(context.Background(), none)
	NewStartupGate().Barrier(context.Background(), some)
	if none.calls.Load() != 0 || some.calls.Load() != 1 {
		t.Fatalf("%d %d", none.calls.Load(), some.calls.Load())
	}
}

func TestNotesAreTakenOnceAndTheInterruptFlagIsIndependent(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	calls, secs, note := 5, uint64(90), "n"
	g.rt.RecordFailReason(key, "boom")
	g.rt.RecordCapReached(key, calls)
	g.rt.RecordTimeLimited(key, secs)
	g.rt.RecordCompactionNote(key, note)
	g.rt.RecordModelSwitchNote(key, "m")
	g.rt.setInterrupt(key, true)
	got := g.rt.TakeNotes(key)
	if *got.FailReason != "boom" || *got.CapReached != 5 || *got.TimeLimited != 90 || *got.Compaction != "n" || *got.ModelSwitch != "m" {
		t.Fatalf("%+v", got)
	}
	if again := g.rt.TakeNotes(key); again.FailReason != nil || again.CapReached != nil {
		t.Fatal("notes are taken once")
	}
	if !g.rt.UserInterrupted(key) || !g.rt.ClearUserInterrupt(key) || g.rt.ClearUserInterrupt(key) {
		t.Fatal("interrupt flag")
	}
	if len(g.rt.notes) != 0 {
		t.Fatal("empty note records must be dropped")
	}
}
