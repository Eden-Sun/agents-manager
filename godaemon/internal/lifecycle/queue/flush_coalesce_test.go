package queue

import (
	"context"
	"sync/atomic"
	"testing"
)

func flushTasks(e *env) int {
	n := 0
	for _, name := range e.tasks.Unfinished() {
		if name == "queued-flush" {
			n++
		}
	}
	return n
}

func TestWakeUpsThatArriveWhileOneFlushWaitsForTheBotShareThatFlush(t *testing.T) {
	e := newEnv(t)
	guard, err := e.locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	for range 50 {
		e.s.ScheduleFlushQueued("b")
	}
	waiting := flushTasks(e)
	guard.Unlock()
	if waiting != 1 {
		t.Fatalf("50 wake-ups behind a held bot lock must leave one waiting flush, got %d", waiting)
	}
	eventually(t, "the waiting flush delivers the prompt", func() bool { return e.f.typedCount() == 1 })
	eventually(t, "the flush task ends", func() bool { return flushTasks(e) == 0 })
}

func TestAWakeUpThatArrivesWhileAFlushIsRunningStillGetsItsOwnFlush(t *testing.T) {
	e := newEnv(t)
	var during atomic.Int32
	e.s.beforeClaim = func(bot string) {
		if during.Load() != 0 {
			return
		}
		e.s.ScheduleFlushQueued(bot)
		e.s.ScheduleFlushQueued(bot)
		during.Store(int32(flushTasks(e)))
	}
	e.s.ScheduleFlushQueued("b")
	eventually(t, "the flush reaches the claim", func() bool { return during.Load() != 0 })
	if got := during.Load(); got != 2 {
		t.Fatalf("a flush that already read the queue cannot stand in for a later wake-up: want the running flush plus one waiting, got %d", got)
	}
	eventually(t, "both flush tasks end", func() bool { return flushTasks(e) == 0 })
	if e.f.typedCount() != 1 {
		t.Fatalf("the prompt is delivered once, got %d", e.f.typedCount())
	}
}
