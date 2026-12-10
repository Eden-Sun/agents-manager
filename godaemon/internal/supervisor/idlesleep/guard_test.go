package idlesleep

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func freshGuard(t *testing.T) *sweepGuard {
	t.Helper()
	sweeping.Store(false)
	g := takeSweepGuard()
	if g == nil {
		t.Fatal("first sweep should acquire the guard")
	}
	t.Cleanup(func() { sweeping.Store(false) })
	return g
}

func TestIdleSweepReleasesItsGuardWhenTheRoundPanics(t *testing.T) {
	g := freshGuard(t)
	runSweepTask(context.Background(), g, func(context.Context) { panic("injected idle-sweep panic") }, SweepTimeout)
	if sweeping.Load() || takeSweepGuard() == nil {
		t.Fatal("panic left the guard set")
	}
}

func TestIdleSweepCadenceRecoversFromABackwardClock(t *testing.T) {
	t0 := time.Now()
	if sweepDue(&t0, t0.Add(59*time.Second)) || !sweepDue(&t0, t0.Add(60*time.Second)) {
		t.Fatal("cadence")
	}
	later := t0.Add(60 * time.Second)
	if !sweepDue(&later, t0) {
		t.Fatal("a backwards reading must not suppress future sweeps")
	}
}

func TestIdleSweepReleasesItsGuardWhenTheRoundReturnsEarly(t *testing.T) {
	g := freshGuard(t)
	if runSweepTask(context.Background(), g, func(context.Context) {}, SweepTimeout) {
		t.Fatal("an early return is not a timeout")
	}
	if sweeping.Load() || takeSweepGuard() == nil {
		t.Fatal("early return left the guard set")
	}
}

func TestIdleSweepJoinsATimedOutRoundBeforeReleasingItsGuard(t *testing.T) {
	g := freshGuard(t)
	var finished atomic.Bool
	timedOut := runSweepTask(context.Background(), g, func(rctx context.Context) {
		<-rctx.Done()
		time.Sleep(20 * time.Millisecond)
		finished.Store(true)
	}, 50*time.Millisecond)
	if !timedOut {
		t.Fatal("the stuck sweep was not reported as timed out")
	}
	if !finished.Load() {
		t.Fatal("the timed-out round was abandoned instead of joined")
	}
	if sweeping.Load() || takeSweepGuard() == nil {
		t.Fatal("timeout left the guard set")
	}
}

func TestIdleSweepKeepsItsGuardWhileARoundIgnoresCancellation(t *testing.T) {
	g := freshGuard(t)
	prev := sweepJoinLimit
	sweepJoinLimit = 20 * time.Millisecond
	t.Cleanup(func() { sweepJoinLimit = prev })
	block := make(chan struct{})
	done := make(chan struct{})
	timedOut := runSweepTask(context.Background(), g, func(context.Context) {
		defer close(done)
		<-block
	}, 30*time.Millisecond)
	if !timedOut {
		t.Fatal("the stuck sweep was not reported as timed out")
	}
	if takeSweepGuard() != nil {
		t.Fatal("a round still running must keep the guard so the next sweep cannot overlap it")
	}
	close(block)
	<-done
	deadline := time.Now().Add(time.Second)
	for sweeping.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the guard was not released after the stuck round returned")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestIdleSweepStopsAndReleasesItsGuardOnDaemonShutdown(t *testing.T) {
	g := freshGuard(t)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	result := make(chan bool, 1)
	go func() {
		result <- runSweepTask(ctx, g, func(rctx context.Context) {
			close(started)
			<-rctx.Done()
		}, SweepTimeout)
	}()
	<-started
	cancel()
	select {
	case timedOut := <-result:
		if timedOut {
			t.Fatal("shutdown cancellation is not a timeout")
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown must cancel an active sweep promptly")
	}
	if sweeping.Load() || takeSweepGuard() == nil {
		t.Fatal("shutdown left the guard set")
	}
}
