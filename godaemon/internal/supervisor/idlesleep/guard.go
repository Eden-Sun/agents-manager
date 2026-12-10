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

func runSweepTask(ctx context.Context, g *sweepGuard, round func(context.Context), timeout time.Duration) bool {
	defer g.release()
	if ctx.Err() != nil {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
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
	case <-ctx.Done():
		return false
	case <-rctx.Done():
		select {
		case <-done:
			return false
		default:
		}
		if ctx.Err() != nil {
			return false
		}
		slog.Warn("idle sweep round timed out; cancelling this round and retrying later", "timeout_seconds", int64(timeout/time.Second))
		return true
	}
}
