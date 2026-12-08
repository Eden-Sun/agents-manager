package portstest

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeTimer struct {
	clk      *FakeClock
	deadline int64
	ch       chan time.Time
	active   bool
}

func (t *fakeTimer) C() <-chan time.Time {
	return t.ch
}

func (t *fakeTimer) Stop() bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	t.active = false
	return was
}

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	t.deadline = t.clk.monoNS + d.Nanoseconds()
	t.active = true
	t.clk.ensureTimerLocked(t)
	if t.deadline <= t.clk.monoNS {
		t.fireLocked(time.Unix(0, t.clk.wallNS).UTC())
	}
	return was
}

func (t *fakeTimer) fireLocked(now time.Time) {
	if !t.active {
		return
	}
	t.active = false
	select {
	case t.ch <- now:
	default:
	}
}

type FakeClock struct {
	mu     sync.Mutex
	wallNS int64
	monoNS int64
	timers []*fakeTimer
}

func NewFakeClock(initialMS ports.UnixMillis) *FakeClock {
	return &FakeClock{wallNS: initialMS * int64(time.Millisecond)}
}

func (c *FakeClock) PortMode() ports.Mode {
	return ports.ModeReplay
}

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Unix(0, c.wallNS).UTC()
}

func (c *FakeClock) NowUnixMS() ports.UnixMillis {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wallNS / int64(time.Millisecond)
}

func (c *FakeClock) MonoNow() ports.MonoTime {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ports.MonoTime(c.monoNS)
}

func (c *FakeClock) Since(t ports.MonoTime) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Duration(c.monoNS - int64(t))
}

func (c *FakeClock) Set(ms ports.UnixMillis) {
	c.mu.Lock()
	c.wallNS = ms * int64(time.Millisecond)
	c.mu.Unlock()
}

func (c *FakeClock) Advance(d time.Duration) ports.UnixMillis {
	c.mu.Lock()
	defer c.mu.Unlock()
	ns := d.Nanoseconds()
	c.wallNS += ns
	c.monoNS += ns
	now := time.Unix(0, c.wallNS).UTC()
	kept := c.timers[:0]
	for _, t := range c.timers {
		if !t.active {
			continue
		}
		if t.deadline <= c.monoNS {
			t.fireLocked(now)
			continue
		}
		kept = append(kept, t)
	}
	c.timers = kept
	return c.wallNS / int64(time.Millisecond)
}

func (c *FakeClock) ensureTimerLocked(t *fakeTimer) {
	for _, existing := range c.timers {
		if existing == t {
			return
		}
	}
	c.timers = append(c.timers, t)
}

func (c *FakeClock) NewTimer(d time.Duration) ports.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{
		clk:      c,
		deadline: c.monoNS + d.Nanoseconds(),
		ch:       make(chan time.Time, 1),
		active:   true,
	}
	if d <= 0 {
		t.fireLocked(time.Unix(0, c.wallNS).UTC())
		return t
	}
	c.timers = append(c.timers, t)
	return t
}

func (c *FakeClock) After(d time.Duration) <-chan time.Time {
	return c.NewTimer(d).C()
}

func (c *FakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	timer := c.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctxErr(ctx)
	}
}
