package portstest

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeTimer struct {
	clk      *FakeClock
	id       uint64
	deadline int64
	ch       chan time.Time
	active   bool
}

func (t *fakeTimer) C() <-chan time.Time {
	return t.ch
}

func drainTimeChan(ch chan time.Time) {
	select {
	case <-ch:
	default:
	}
}

func (t *fakeTimer) Stop() bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	t.active = false
	drainTimeChan(t.ch)
	t.clk.broadcastLocked()
	return was
}

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	drainTimeChan(t.ch)
	t.deadline = t.clk.monoNS + d.Nanoseconds()
	t.active = true
	t.clk.ensureTimerLocked(t)
	if t.deadline <= t.clk.monoNS {
		t.fireLocked(time.Unix(0, t.clk.wallNS).UTC())
	}
	t.clk.broadcastLocked()
	return was
}

func (t *fakeTimer) fireLocked(at time.Time) {
	if !t.active {
		return
	}
	t.active = false
	drainTimeChan(t.ch)
	t.ch <- at
}

type FakeClock struct {
	mu     sync.Mutex
	cond   *sync.Cond
	wallNS int64
	monoNS int64
	nextID uint64
	timers []*fakeTimer
}

func NewFakeClock(initialMS ports.UnixMillis) *FakeClock {
	c := &FakeClock{wallNS: initialMS * int64(time.Millisecond)}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *FakeClock) initCondLocked() {
	if c.cond == nil {
		c.cond = sync.NewCond(&c.mu)
	}
}

func (c *FakeClock) broadcastLocked() {
	if c.cond != nil {
		c.cond.Broadcast()
	}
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

func (c *FakeClock) activeCountLocked() int {
	n := 0
	for _, t := range c.timers {
		if t.active {
			n++
		}
	}
	return n
}

func (c *FakeClock) Waiters() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeCountLocked()
}

func (c *FakeClock) BlockUntilWaiters(n int) {
	c.mu.Lock()
	c.initCondLocked()
	for c.activeCountLocked() < n {
		c.cond.Wait()
	}
	c.mu.Unlock()
}

func (c *FakeClock) nextDueLocked(targetMono int64) *fakeTimer {
	var best *fakeTimer
	for _, t := range c.timers {
		if !t.active || t.deadline > targetMono {
			continue
		}
		if best == nil || t.deadline < best.deadline || (t.deadline == best.deadline && t.id < best.id) {
			best = t
		}
	}
	return best
}

func (c *FakeClock) pruneInactiveLocked() {
	kept := c.timers[:0]
	for _, t := range c.timers {
		if t.active {
			kept = append(kept, t)
		}
	}
	c.timers = kept
}

func (c *FakeClock) Advance(d time.Duration) ports.UnixMillis {
	return c.AdvanceWithWaiters(d, 0)
}

func (c *FakeClock) AdvanceWithWaiters(d time.Duration, minWaiters int) ports.UnixMillis {
	c.mu.Lock()
	c.initCondLocked()
	targetMono := c.monoNS + d.Nanoseconds()
	targetWall := c.wallNS + d.Nanoseconds()
	for {
		t := c.nextDueLocked(targetMono)
		if t == nil {
			break
		}
		step := t.deadline - c.monoNS
		c.monoNS = t.deadline
		c.wallNS += step
		t.fireLocked(time.Unix(0, c.wallNS).UTC())
		c.pruneInactiveLocked()
		c.broadcastLocked()
		if minWaiters > 0 {
			for c.activeCountLocked() < minWaiters {
				c.cond.Wait()
			}
		}
	}
	c.monoNS = targetMono
	c.wallNS = targetWall
	c.pruneInactiveLocked()
	out := c.wallNS / int64(time.Millisecond)
	c.mu.Unlock()
	return out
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
	c.initCondLocked()
	c.nextID++
	t := &fakeTimer{
		clk:      c,
		id:       c.nextID,
		deadline: c.monoNS + d.Nanoseconds(),
		ch:       make(chan time.Time, 1),
		active:   true,
	}
	if d <= 0 {
		t.fireLocked(time.Unix(0, c.wallNS).UTC())
		c.broadcastLocked()
		return t
	}
	c.timers = append(c.timers, t)
	c.broadcastLocked()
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
