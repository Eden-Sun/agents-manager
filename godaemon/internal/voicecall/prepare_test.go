package voicecall

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type lockCounting struct {
	*fakeBots
	locks, processes, composers *atomic.Int64
}

func (b lockCounting) Lock(ctx context.Context, id string) (func(), error) {
	b.locks.Add(1)
	return b.fakeBots.Lock(ctx, id)
}

func (b lockCounting) Process(ctx context.Context, id, run string) (Process, error) {
	b.processes.Add(1)
	return b.fakeBots.Process(ctx, id, run)
}

func (b lockCounting) Composer(ctx context.Context, id, run string) (string, error) {
	b.composers.Add(1)
	return b.fakeBots.Composer(ctx, id, run)
}

func preparing(b *fakeBots) (*Service, *fakeAudio, lockCounting) {
	s, a := newService(b)
	counted := lockCounting{b, &atomic.Int64{}, &atomic.Int64{}, &atomic.Int64{}}
	s.Bots = counted
	return s, a, counted
}

func TestPreparingOnlyReads(t *testing.T) {
	b := newBots()
	s, a, counted := preparing(b)
	s.Talk = &cuedTalk{cued: make(chan time.Duration, 1)}
	s.Prepare(t.Context(), "b1")
	if counted.processes.Load() != 1 || counted.composers.Load() != 1 {
		t.Fatal("nothing was prepared", counted.processes.Load(), counted.composers.Load())
	}
	if _, live := s.ActiveCall(); live || counted.locks.Load() != 0 || a.dev != nil || len(b.sent()) != 0 || b.typed != "" {
		t.Fatal("preparing did something", live, counted.locks.Load(), a.dev, b.sent(), b.typed)
	}
}

func TestPreparingSkipsAStoppedOrForeignBot(t *testing.T) {
	for name, edit := range map[string]func(b *fakeBots){
		"stopped": func(b *fakeBots) { b.running = false },
		"foreign": func(b *fakeBots) { b.foreign = true },
	} {
		b := newBots()
		edit(b)
		s, _, counted := preparing(b)
		s.Prepare(t.Context(), "b1")
		if counted.processes.Load()+counted.composers.Load() != 0 {
			t.Error(name)
		}
	}
}

func TestPreparingLeavesAHeldCallAndAnotherBotsCallAlone(t *testing.T) {
	for _, hold := range []bool{true, false} {
		b := newBots()
		s, _ := newService(b)
		s.Timing.Hold = time.Minute
		c, l := dial(t, s)
		waitState(t, l, listening)
		if hold {
			c.Hold(l)
		}
		keys := len(b.sent())
		s.Prepare(t.Context(), "b2")
		time.Sleep(20 * time.Millisecond)
		if bot, live := s.ActiveCall(); !live || bot != "b1" || c.isHeld() != hold || len(b.sent()) != keys {
			t.Fatal(hold, bot, live, c.isHeld(), b.sent())
		}
	}
}

func TestWhatChangedAfterPreparingDecidesTheCall(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(b *fakeBots)
		want string
	}{
		"stopped": {func(b *fakeBots) { b.running = false }, RefuseNotRunning},
		"draft":   {func(b *fakeBots) { b.composer = "draft" }, RefuseDraft},
		"dialog":  {func(b *fakeBots) { b.composer = "dialog" }, RefuseDialog},
		"blocked": {func(b *fakeBots) { b.blocked = true }, RefuseDialog},
	} {
		b := newBots()
		s, _ := newService(b)
		s.Prepare(t.Context(), "b1")
		b.set(c.edit)
		_, l, no := s.Start(context.Background(), "b1")
		if no != nil {
			t.Fatal(name, no)
		}
		if end := waitEnd(t, l); end.Reason != c.want || len(b.sent()) != 0 {
			t.Error(name, end, b.sent())
		}
	}
	b := newBots()
	s, a := newService(b)
	s.Prepare(t.Context(), "b1")
	b.set(func(b *fakeBots) { b.run, b.proc.PID = "run-2", 5151 })
	c, l := dial(t, s)
	waitState(t, l, listening)
	if a.pid != 5151 || c.runID != "run-2" {
		t.Error("restarted bot", a.pid, c.runID)
	}
}
