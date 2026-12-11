package core

import (
	"bytes"
	"context"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSlotRemainsOccupiedUntilRealJoin(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	_, err := registry.SpawnTracked(RunTurnKey{RunID: "r1", TurnID: "t1"}, func(ctx context.Context) (TurnOutcome, error) {
		started <- ctx
		<-release
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := <-started
	if !registry.IsActive("r1") {
		t.Fatal("slot must be active after spawn")
	}
	_, err = registry.SpawnTracked(RunTurnKey{RunID: "r1", TurnID: "t2"}, func(context.Context) (TurnOutcome, error) {
		return TurnCompleted(), nil
	})
	if err != ErrAlreadyRunning("t1") {
		t.Fatalf("duplicate spawn: %v, want AlreadyRunning(t1)", err)
	}
	joined := callAsync(func() (TurnOutcome, error) { return registry.CancelAndJoin("r1") })
	<-ctx.Done()
	assertPending(t, joined)
	close(release)
	if c := awaitCall(t, joined); c.err != nil || c.outcome != TurnCompleted() {
		t.Fatalf("cancel_and_join = %v, %v", c.outcome, c.err)
	}
	if registry.IsActive("r1") {
		t.Fatal("slot must be removed after join")
	}
	if _, err := registry.CancelAndJoin("r1"); err != ErrNotFound() {
		t.Fatalf("second cancel_and_join: %v, want NotFound", err)
	}
}

func TestNotFoundIsAConservativeError(t *testing.T) {
	registry := NewAPIBotRegistry()
	if _, err := registry.CancelAndJoin("nonexistent_run"); err != ErrNotFound() {
		t.Fatalf("got %v, want NotFound", err)
	}
}

func TestRunStopJoinDistinguishesEmptyFromARealJoin(t *testing.T) {
	registry := NewAPIBotRegistry()
	idle, err := registry.StopAndJoinRun("idle")
	if err != nil || idle != (RunStopJoin{kind: stopNoLiveRunner}) {
		t.Fatalf("idle: %v, %v", idle, err)
	}

	entered := make(chan struct{})
	_, err = registry.SpawnTracked(RunTurnKey{RunID: "live", TurnID: "turn-live"}, func(ctx context.Context) (TurnOutcome, error) {
		close(entered)
		<-ctx.Done()
		return TurnCancelled(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	got, err := registry.StopAndJoinRun("live")
	want := RunStopJoin{kind: stopJoined, turnID: "turn-live", outcome: TurnCancelled()}
	if err != nil || got != want {
		t.Fatalf("stop: %v, %v; want %v", got, err, want)
	}
	if registry.IsActive("live") {
		t.Fatal("slot must be removed after stop")
	}
}

func TestPanicIsTypedAsTaskPanicked(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	_, err := registry.SpawnTracked(RunTurnKey{RunID: "r_panic", TurnID: "t_panic"}, func(ctx context.Context) (TurnOutcome, error) {
		<-ctx.Done()
		panic("controlled simulation panic for test")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CancelAndJoin("r_panic"); err != ErrTaskPanicked() {
		t.Fatalf("got %v, want TaskPanicked", err)
	}
	if registry.IsActive("r_panic") {
		t.Fatal("slot must be removed after a panic")
	}
}

func TestConcurrentCancelAndJoinShareOutcome(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_conc", TurnID: "t_conc"}, func(ctx context.Context) (TurnOutcome, error) {
		started <- ctx
		<-release
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := <-started
	first := callAsync(func() (TurnOutcome, error) { return registry.CancelAndJoin("r_conc") })
	<-ctx.Done()
	second := callAsync(ticket.Join)
	assertPending(t, first)
	assertPending(t, second)
	if !registry.IsActive("r_conc") {
		t.Fatal("slot must stay active until the runner finishes")
	}
	close(release)
	for _, ch := range []<-chan joinCall{first, second} {
		c := awaitCall(t, ch)
		if c.err != nil || c.outcome != TurnCompleted() {
			t.Fatalf("join = %v, %v", c.outcome, c.err)
		}
	}
	if registry.IsActive("r_conc") {
		t.Fatal("slot must be removed after join")
	}
}

func TestChannelClosedEarlyWhenSupervisorDropsPrematurely(t *testing.T) {
	j := &registryJoin{done: make(chan struct{})}
	close(j.done)
	if _, err := j.wait(); err != ErrChannelClosedEarly() {
		t.Fatalf("got %v, want ChannelClosedEarly", err)
	}
}

func TestCompleteVersusCancelInterleavingThirtyTwoRounds(t *testing.T) {
	deadlockGuard(t)
	var witness atomic.Int64
	for i := 0; i < 32; i++ {
		registry := NewAPIBotRegistry()
		runID := "run_" + strconv.Itoa(i)
		key := RunTurnKey{RunID: runID, TurnID: "turn_" + runID}
		started := make(chan context.Context, 1)
		release := make(chan struct{})
		_, err := registry.SpawnTracked(key, func(ctx context.Context) (TurnOutcome, error) {
			started <- ctx
			if i%2 == 0 {
				<-ctx.Done()
				return TurnCancelled(), nil
			}
			<-release
			witness.Add(1)
			return TurnCompleted(), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx := <-started
		if i%2 == 0 {
			got, err := registry.CancelAndJoin(runID)
			if err != nil || got != TurnCancelled() {
				t.Fatalf("round %d: %v, %v; want Cancelled", i, got, err)
			}
		} else {
			pending := callAsync(func() (TurnOutcome, error) { return registry.CancelAndJoin(runID) })
			<-ctx.Done()
			assertPending(t, pending)
			close(release)
			if c := awaitCall(t, pending); c.err != nil || c.outcome != TurnCompleted() {
				t.Fatalf("round %d: %v, %v; want Completed", i, c.outcome, c.err)
			}
		}
		if registry.IsActive(runID) {
			t.Fatalf("round %d: slot still active", i)
		}
	}
	if witness.Load() != 16 {
		t.Fatalf("witness = %d, want 16", witness.Load())
	}
}

func TestLateJoinAfterActualSlotRemoval(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	release := make(chan struct{})
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_late", TurnID: "t_late"}, func(ctx context.Context) (TurnOutcome, error) {
		<-ctx.Done()
		<-release
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !registry.IsActive("r_late") {
		t.Fatal("slot must be active")
	}
	legacy := callAsync(func() (TurnOutcome, error) { return registry.CancelAndJoin("r_late") })
	assertPending(t, legacy)
	close(release)
	if c := awaitCall(t, legacy); c.err != nil || c.outcome != TurnCompleted() {
		t.Fatalf("legacy join = %v, %v", c.outcome, c.err)
	}
	if registry.IsActive("r_late") {
		t.Fatal("slot must be removed")
	}
	if _, err := registry.CancelAndJoin("r_late"); err != ErrNotFound() {
		t.Fatalf("after removal: %v, want NotFound", err)
	}
	if got, err := ticket.Join(); err != nil || got != TurnCompleted() {
		t.Fatalf("late ticket join = %v, %v", got, err)
	}
}

func TestOldTurnTicketCannotAffectNewTurnSameRun(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	release1 := make(chan struct{})
	ticket1, err := registry.SpawnTracked(RunTurnKey{RunID: "r_turns", TurnID: "t1"}, func(context.Context) (TurnOutcome, error) {
		<-release1
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	obs1, ok := registry.subscribeObserver("r_turns")
	if !ok {
		t.Fatal("slot exists")
	}
	close(release1)
	if got, err := obs1.wait(); err != nil || got != TurnCompleted() {
		t.Fatalf("turn 1 = %v, %v", got, err)
	}
	if registry.slotCount() != 0 || registry.IsActive("r_turns") {
		t.Fatal("slot must be empty after turn 1")
	}

	release2 := make(chan struct{})
	started := make(chan context.Context, 1)
	ticket2, err := registry.SpawnTracked(RunTurnKey{RunID: "r_turns", TurnID: "t2"}, func(ctx context.Context) (TurnOutcome, error) {
		started <- ctx
		<-release2
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t2ctx := <-started
	if !registry.IsActive("r_turns") {
		t.Fatal("turn 2 must be active")
	}
	ticket1.Cancel()
	if got, err := ticket1.Join(); err != nil || got != TurnCompleted() {
		t.Fatalf("old ticket join = %v, %v", got, err)
	}
	if t2ctx.Err() != nil {
		t.Fatal("cancelling the old ticket must not cancel the new turn")
	}
	if !registry.IsActive("r_turns") {
		t.Fatal("old ticket must not clear the new turn's slot")
	}
	close(release2)
	if got, err := ticket2.Join(); err != nil || got != TurnCompleted() {
		t.Fatalf("turn 2 join = %v, %v", got, err)
	}
	if registry.IsActive("r_turns") || registry.slotCount() != 0 {
		t.Fatal("slot must be empty after turn 2")
	}
}

func TestTicketCancelAndJoinStopsRunner(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_cancel_t", TurnID: "t_cancel_t"}, func(ctx context.Context) (TurnOutcome, error) {
		<-ctx.Done()
		return TurnCancelled(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ticket.Cancel()
	if got, err := ticket.Join(); err != nil || got != TurnCancelled() {
		t.Fatalf("join = %v, %v", got, err)
	}
	if registry.IsActive("r_cancel_t") {
		t.Fatal("slot must be removed")
	}
}

func TestTicketDroppedDoesNotCancelOrAbortRunnerAndSupervisionStaysIntact(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	started := make(chan struct{})
	checked := make(chan struct{})
	release := make(chan struct{})
	_, err := registry.SpawnTracked(RunTurnKey{RunID: "r_drop_t", TurnID: "t_drop_t"}, func(ctx context.Context) (TurnOutcome, error) {
		close(started)
		<-checked
		if ctx.Err() != nil {
			t.Error("runner was cancelled by dropping its ticket")
		}
		<-release
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	obs, ok := registry.subscribeObserver("r_drop_t")
	if !ok {
		t.Fatal("slot exists")
	}
	if !registry.IsActive("r_drop_t") {
		t.Fatal("slot must stay active")
	}
	close(checked)
	close(release)
	if got, err := obs.wait(); err != nil || got != TurnCompleted() {
		t.Fatalf("observer = %v, %v", got, err)
	}
	if registry.IsActive("r_drop_t") || registry.slotCount() != 0 {
		t.Fatal("slot must be empty after completion")
	}
}

func TestWaiterDropDoesNotBreakSubsequentTicketJoin(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	release := make(chan struct{})
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_wait_drop", TurnID: "t_wait_drop"}, func(context.Context) (TurnOutcome, error) {
		<-release
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dropped := callAsync(func() (TurnOutcome, error) { return registry.CancelAndJoin("r_wait_drop") })
	assertPending(t, dropped)
	close(release)
	got, err := ticket.Join()
	if err != nil || got != TurnCompleted() {
		t.Fatalf("ticket join = %v, %v", got, err)
	}
	if registry.IsActive("r_wait_drop") {
		t.Fatal("slot must be removed")
	}
}

func TestTicketPanicIsTypedAsTaskPanicked(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_ticket_panic", TurnID: "t_ticket_panic"}, func(context.Context) (TurnOutcome, error) {
		panic("controlled panic for ticket join")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ticket.Join(); err != ErrTaskPanicked() {
		t.Fatalf("got %v, want TaskPanicked", err)
	}
	if registry.IsActive("r_ticket_panic") {
		t.Fatal("slot must be removed")
	}
}

func TestRepeatDuplicateSpawnRejectionAndDropSlotsRemainZeroN64(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	const n = 64
	for i := 0; i < n; i++ {
		runID := "run_cycle_" + strconv.Itoa(i)
		initTurn := "turn_init_" + strconv.Itoa(i)
		release := make(chan struct{})
		_, err := registry.SpawnTracked(RunTurnKey{RunID: runID, TurnID: initTurn}, func(context.Context) (TurnOutcome, error) {
			<-release
			return TurnCompleted(), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = registry.SpawnTracked(RunTurnKey{RunID: runID, TurnID: "turn_dup_" + strconv.Itoa(i)}, func(context.Context) (TurnOutcome, error) {
			return TurnCompleted(), nil
		})
		if err != ErrAlreadyRunning(initTurn) {
			t.Fatalf("round %d: duplicate spawn = %v", i, err)
		}
		obs, ok := registry.subscribeObserver(runID)
		if !ok {
			t.Fatalf("round %d: slot missing", i)
		}
		close(release)
		if got, err := obs.wait(); err != nil || got != TurnCompleted() {
			t.Fatalf("round %d: observer = %v, %v", i, got, err)
		}
		if registry.slotCount() != 0 {
			t.Fatalf("round %d: slot count = %d", i, registry.slotCount())
		}
	}
	if registry.slotCount() != 0 {
		t.Fatal("slots must be zero after the loop")
	}
}

func TestObserverStillReadsTheOutcomeAfterTheSlotIsReclaimed(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	release := make(chan struct{})
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_watch_recycle", TurnID: "t_watch_recycle"}, func(context.Context) (TurnOutcome, error) {
		<-release
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	obs, ok := registry.subscribeObserver("r_watch_recycle")
	if !ok {
		t.Fatal("slot exists")
	}
	close(release)
	if got, err := ticket.Join(); err != nil || got != TurnCompleted() {
		t.Fatalf("ticket join = %v, %v", got, err)
	}
	if registry.slotCount() != 0 {
		t.Fatal("slot must be reclaimed")
	}
	for k := 0; k < 2; k++ {
		if got, err := obs.wait(); err != nil || got != TurnCompleted() {
			t.Fatalf("observer read %d = %v, %v", k, got, err)
		}
	}
}

func TestTwoConcurrentWaitersBothSeeTheOutcome(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_two_waiters", TurnID: "t_two_waiters"}, func(ctx context.Context) (TurnOutcome, error) {
		started <- ctx
		<-release
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := <-started
	waiterA := callAsync(func() (TurnOutcome, error) { return registry.CancelAndJoin("r_two_waiters") })
	<-ctx.Done()
	waiterB := callAsync(ticket.Join)
	assertPending(t, waiterA)
	assertPending(t, waiterB)
	close(release)
	for _, ch := range []<-chan joinCall{waiterA, waiterB} {
		if c := awaitCall(t, ch); c.err != nil || c.outcome != TurnCompleted() {
			t.Fatalf("waiter = %v, %v", c.outcome, c.err)
		}
	}
	if registry.IsActive("r_two_waiters") {
		t.Fatal("slot must be removed after both waiters joined")
	}
}

func TestRunnerThatExitsWithoutReturningIsJoinFailed(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	started := make(chan context.Context, 1)
	_, err := registry.SpawnTracked(RunTurnKey{RunID: "r_goexit", TurnID: "t_goexit"}, func(ctx context.Context) (TurnOutcome, error) {
		started <- ctx
		<-ctx.Done()
		runtime.Goexit()
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := <-started
	joined := callAsync(func() (TurnOutcome, error) { return registry.CancelAndJoin("r_goexit") })
	<-ctx.Done()
	if c := awaitCall(t, joined); c.err != ErrJoinFailed() {
		t.Fatalf("join = %v, %v; want JoinFailed", c.outcome, c.err)
	}
	if registry.IsActive("r_goexit") || registry.slotCount() != 0 {
		t.Fatal("slot must be removed after a Goexit")
	}
}

func TestTicketJoinAfterGoexitIsJoinFailed(t *testing.T) {
	deadlockGuard(t)
	registry := NewAPIBotRegistry()
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_goexit_t", TurnID: "t_goexit_t"}, func(context.Context) (TurnOutcome, error) {
		runtime.Goexit()
		return TurnCompleted(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ticket.Join(); err != ErrJoinFailed() {
		t.Fatalf("ticket join: %v, want JoinFailed", err)
	}
	if registry.IsActive("r_goexit_t") {
		t.Fatal("slot must be removed after a Goexit")
	}
}

func TestPanicLogsOnlyTheValueTypeNotTheValue(t *testing.T) {
	deadlockGuard(t)
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	registry := NewAPIBotRegistry()
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r_log", TurnID: "t_log"}, func(context.Context) (TurnOutcome, error) {
		panic("SECRET-PANIC-VALUE-512")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ticket.Join(); err != ErrTaskPanicked() {
		t.Fatalf("join: %v, want TaskPanicked", err)
	}
	out := buf.String()
	if !strings.Contains(out, "panic_type=") || !strings.Contains(out, "string") {
		t.Fatalf("log misses the panic type: %s", out)
	}
	if strings.Contains(out, "SECRET-PANIC-VALUE-512") {
		t.Fatalf("log leaked the panic value: %s", out)
	}
}

func TestCancelSignalledReportsOnlyALiveSlotWhoseContextWasCancelled(t *testing.T) {
	registry := NewAPIBotRegistry()
	release := make(chan struct{})
	ticket, err := registry.SpawnTracked(RunTurnKey{RunID: "r1", TurnID: "t1"}, func(ctx context.Context) (TurnOutcome, error) {
		<-release
		return TurnCancelled(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if registry.CancelSignalled("r1") || registry.CancelSignalled("missing") {
		t.Fatal("nothing was cancelled yet")
	}
	ticket.Cancel()
	if !registry.CancelSignalled("r1") {
		t.Fatal("a cancelled live slot reports the signal")
	}
	close(release)
	if _, err := ticket.Join(); err != nil {
		t.Fatal(err)
	}
	if registry.CancelSignalled("r1") {
		t.Fatal("a joined slot is gone")
	}
}
