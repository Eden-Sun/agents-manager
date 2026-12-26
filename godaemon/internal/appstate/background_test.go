package appstate

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func within(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %s", what, d)
	}
}

func TestPanickingTaskLeavesProcessAndReleasesBotLock(t *testing.T) {
	st := New("boot")
	var sibling atomic.Bool
	st.Go(context.Background(), "panicky", func(ctx context.Context) {
		g, err := st.BotLocks.LockBot(ctx, "bot-x")
		if err != nil {
			t.Errorf("LockBot: %v", err)
			return
		}
		defer g.Unlock()
		panic("boom")
	})
	st.Go(context.Background(), "sibling", func(context.Context) { sibling.Store(true) })

	within(t, 2*time.Second, "Wait after panic", st.Wait)
	if !sibling.Load() {
		t.Fatal("sibling task did not run to completion")
	}
	g, ok := st.BotLocks.TryLockBot("bot-x")
	if !ok {
		t.Fatal("bot lock still held after the panicking task")
	}
	g.Unlock()
	st.Stop()
}

func TestTaskStartedAfterStopIsStillJoined(t *testing.T) {
	b := NewBackground()
	b.Stop()
	var finished atomic.Bool
	b.Go(context.Background(), "late", func(ctx context.Context) {
		<-ctx.Done()
		time.Sleep(10 * time.Millisecond)
		finished.Store(true)
	})
	within(t, 2*time.Second, "Wait", b.Wait)
	if !finished.Load() {
		t.Fatal("Wait returned before a task started after Stop finished")
	}
}

func TestGoDuringWaitIsJoinedByThatWait(t *testing.T) {
	b := NewBackground()
	release := make(chan struct{})
	b.Go(context.Background(), "first", func(context.Context) { <-release })

	waited := make(chan struct{})
	go func() {
		b.Wait()
		close(waited)
	}()
	time.Sleep(10 * time.Millisecond)

	var second atomic.Bool
	b.Go(context.Background(), "second", func(context.Context) {
		time.Sleep(20 * time.Millisecond)
		second.Store(true)
	})
	close(release)

	select {
	case <-waited:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return")
	}
	if !second.Load() {
		t.Fatal("Wait returned while a task registered during Wait was still running")
	}
}

func TestSpawnRestartableRestartsAfterPanics(t *testing.T) {
	b := NewBackground()
	b.restartDelays = []time.Duration{time.Millisecond}
	var runs atomic.Int32
	b.SpawnRestartable("loop", func(context.Context) {
		if runs.Add(1) <= 2 {
			panic("again")
		}
	})
	within(t, 2*time.Second, "Wait", b.Wait)
	if got := runs.Load(); got != 3 {
		t.Fatalf("runs = %d, want 3 (two panics then a clean return)", got)
	}
}

func TestSpawnRestartableStopsDuringBackoff(t *testing.T) {
	b := NewBackground()
	b.restartDelays = []time.Duration{time.Hour}
	var runs atomic.Int32
	started := make(chan struct{}, 1)
	b.SpawnRestartable("loop", func(context.Context) {
		if runs.Add(1) == 1 {
			started <- struct{}{}
		}
		panic("always")
	})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("loop never started")
	}
	for runs.Load() != 1 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)
	b.Stop()
	within(t, 2*time.Second, "Wait after Stop during backoff", b.Wait)
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d after Stop, want 1", got)
	}
}

func TestSpawnRestartableAfterStopDoesNotStart(t *testing.T) {
	b := NewBackground()
	b.Stop()
	var runs atomic.Int32
	b.SpawnRestartable("loop", func(context.Context) { runs.Add(1) })
	within(t, 2*time.Second, "Wait", b.Wait)
	if runs.Load() != 0 {
		t.Fatal("restartable loop started after shutdown")
	}
}

func TestWaitForReportsUnfinishedTasks(t *testing.T) {
	b := NewBackground()
	release := make(chan struct{})
	b.Go(context.Background(), "stuck", func(context.Context) { <-release })
	if got := b.WaitFor(10 * time.Millisecond); len(got) != 1 || got[0] != "stuck" {
		t.Fatalf("WaitFor = %v, want [stuck]", got)
	}
	close(release)
	if got := b.WaitFor(2 * time.Second); got != nil {
		t.Fatalf("WaitFor after release = %v, want nil", got)
	}
}

func TestWaitForLeavesNoGoroutineBehindWhenItTimesOut(t *testing.T) {
	b := NewBackground()
	release := make(chan struct{})
	defer close(release)
	b.Go(context.Background(), "stuck", func(context.Context) { <-release })
	before := runtime.NumGoroutine()
	const calls = 50
	for range calls {
		if got := b.WaitFor(time.Millisecond); len(got) != 1 || got[0] != "stuck" {
			t.Fatalf("WaitFor = %v, want [stuck]", got)
		}
	}
	if after := runtime.NumGoroutine(); after > before+5 {
		t.Fatalf("%d timed-out WaitFor calls left %d goroutines behind", calls, after-before)
	}
}

func TestWaitForSeesTasksStartedWhileWaiting(t *testing.T) {
	b := NewBackground()
	first := make(chan struct{})
	second := make(chan struct{})
	b.Go(context.Background(), "first", func(context.Context) { <-first })
	go func() {
		b.Go(context.Background(), "second", func(context.Context) { <-second })
		close(first)
	}()
	if got := b.WaitFor(100 * time.Millisecond); len(got) != 1 || got[0] != "second" {
		t.Fatalf("a task registered before the first one ended must still be waited for, got %v", got)
	}
	close(second)
	if got := b.WaitFor(2 * time.Second); got != nil {
		t.Fatalf("WaitFor after release = %v", got)
	}
}

func TestCallerContextCancelsOnlyItsTask(t *testing.T) {
	b := NewBackground()
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	cancelled := make(chan struct{})
	b.Go(ctx, "scoped", func(task context.Context) {
		<-task.Done()
		once.Do(func() { close(cancelled) })
	})
	cancel()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("caller context cancel did not reach the task")
	}
	b.Wait()
	if b.root.Err() != nil {
		t.Fatal("root shut down by a single task's context")
	}
	b.Stop()
}

func TestRestartableContextStopsAfterNormalReturn(t *testing.T) {
	b := NewBackground()
	defer b.Stop()
	b.restartDelays = []time.Duration{0}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	b.SpawnRestartableContext(ctx, "sweep", func(context.Context) {
		calls++
		if calls == 1 {
			panic("retry")
		}
		if calls > 2 {
			cancel()
		}
	})
	b.Wait()
	if calls != 2 {
		t.Fatalf("calls=%d", calls)
	}
}
