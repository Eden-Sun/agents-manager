package schedules

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestPollWaitsTheFirstDelayThenTicksEveryIntervalAndKeepsGoingAfterErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var n atomic.Int64
	start := time.Now()
	var first time.Duration
	done := make(chan struct{})
	go func() {
		poll(ctx, func(context.Context) error {
			if n.Add(1) == 1 {
				first = time.Since(start)
			}
			if n.Load() == 4 {
				cancel()
			}
			return errors.New("tick failed")
		}, 150*time.Millisecond, 10*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not stop after cancel")
	}
	if first < 150*time.Millisecond {
		t.Fatalf("first tick after %v, want the first delay", first)
	}
	if n.Load() != 4 {
		t.Fatalf("ticks = %d", n.Load())
	}
}

func TestPollStopsDuringTheFirstDelay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	poll(ctx, func(context.Context) error { called = true; return nil }, time.Hour, time.Hour)
	if called {
		t.Fatal("a canceled poller must not tick")
	}
}

func TestPollerTimingMatchesRust(t *testing.T) {
	if FirstTickDelay != 5*time.Second || TickEvery != 20*time.Second {
		t.Fatalf("first=%v every=%v", FirstTickDelay, TickEvery)
	}
}
