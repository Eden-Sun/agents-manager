package idlesleep

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

var sweeping atomic.Bool

type sweepGuard struct{ once sync.Once }

func takeSweepGuard() *sweepGuard {
	if sweeping.Swap(true) {
		return nil
	}
	return &sweepGuard{}
}

func (g *sweepGuard) release() {
	g.once.Do(func() { sweeping.Store(false) })
}

var lastSweep struct {
	mu  sync.Mutex
	at  time.Time
	set bool
}

func sweepDue(last *time.Time, now time.Time) bool {
	if last == nil {
		return true
	}
	elapsed := now.Sub(*last)
	return elapsed < 0 || elapsed >= time.Duration(sweepEverySecs)*time.Second
}

var sweepJoinLimit = 30 * time.Second

func runSweepTask(ctx context.Context, g *sweepGuard, round func(context.Context), timeout time.Duration) bool {
	if ctx.Err() != nil {
		g.release()
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer g.release()
		defer func() {
			if r := recover(); r != nil {
				slog.Error("idle sweep round panicked", "panic", r)
			}
		}()
		round(rctx)
	}()
	select {
	case <-done:
		return false
	case <-rctx.Done():
	}
	timedOut := ctx.Err() == nil
	cancel()
	join := time.NewTimer(sweepJoinLimit)
	defer join.Stop()
	select {
	case <-done:
	case <-join.C:
		slog.Warn("idle sweep round ignored cancellation; its guard stays held until it returns", "join_limit_seconds", int64(sweepJoinLimit/time.Second))
	}
	if timedOut {
		slog.Warn("idle sweep round timed out; cancelling this round and retrying later", "timeout_seconds", int64(timeout/time.Second))
	}
	return timedOut
}
