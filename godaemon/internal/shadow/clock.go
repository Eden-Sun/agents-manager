package shadow

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ReplayClock struct {
	mu      sync.Mutex
	now     time.Time
	mono    time.Duration
	waiters []*replayWaiter
	nextID  uint64
	notify  []chan struct{}
}

type replayWaiter struct {
	id       uint64
	deadline time.Duration
	ch       chan time.Time
	active   bool
}

type replayTimer struct {
	clock  *ReplayClock
	waiter *replayWaiter
}

var _ ports.Clock = (*ReplayClock)(nil)

func NewReplayClock(start time.Time) *ReplayClock {
	if start.IsZero() {
		start = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	}
	return &ReplayClock{now: start.UTC()}
}

func (c *ReplayClock) PortMode() ports.Mode { return ports.ModeReplay }

func (c *ReplayClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *ReplayClock) NowUnixMS() ports.UnixMillis {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ports.UnixMillis(c.now.UnixMilli())
}

func (c *ReplayClock) MonoNow() ports.MonoTime {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ports.MonoTime(c.mono)
}

func (c *ReplayClock) Since(t ports.MonoTime) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono - time.Duration(t)
}

func (c *ReplayClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
}

func (c *ReplayClock) AdvanceToTSMs(tsMs int64) {
	if tsMs <= 0 {
		return
	}
	target := time.UnixMilli(tsMs).UTC()
	c.mu.Lock()
	delta := target.Sub(c.now)
	c.mu.Unlock()
	if delta > 0 {
		c.Advance(delta)
	}
}

func (c *ReplayClock) Waiters() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, w := range c.waiters {
		if w.active {
			n++
		}
	}
	return n
}

func (c *ReplayClock) BlockUntilWaiters(n int) {
	for {
		c.mu.Lock()
		active := 0
		for _, w := range c.waiters {
			if w.active {
				active++
			}
		}
		if active >= n {
			c.mu.Unlock()
			return
		}
		ch := make(chan struct{}, 1)
		c.notify = append(c.notify, ch)
		c.mu.Unlock()
		<-ch
	}
}

func (c *ReplayClock) notifyWaiterChangeLocked() {
	for _, ch := range c.notify {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	c.notify = nil
}

func (c *ReplayClock) Advance(d time.Duration) {
	c.AdvanceWithWaiters(d, 0)
}

func (c *ReplayClock) AdvanceWithWaiters(d time.Duration, minWaiters int) {
	if d <= 0 {
		return
	}
	c.mu.Lock()
	target := c.mono + d
	c.mu.Unlock()

	for {
		c.mu.Lock()
		nextDeadline := target
		var due []*replayWaiter
		for _, w := range c.waiters {
			if !w.active || w.deadline > target {
				continue
			}
			if w.deadline < nextDeadline {
				nextDeadline = w.deadline
				due = due[:0]
				due = append(due, w)
			} else if w.deadline == nextDeadline {
				due = append(due, w)
			}
		}
		step := nextDeadline - c.mono
		c.mono = nextDeadline
		c.now = c.now.Add(step)
		fireTime := c.now
		if len(due) == 0 {
			c.mu.Unlock()
			return
		}
		for _, w := range due {
			w.active = false
		}
		c.compactWaitersLocked()
		c.notifyWaiterChangeLocked()
		c.mu.Unlock()

		for _, w := range due {
			select {
			case w.ch <- fireTime:
			default:
			}
		}
		if minWaiters > 0 && nextDeadline < target {
			c.BlockUntilWaiters(minWaiters)
		}
	}
}

func (c *ReplayClock) compactWaitersLocked() {
	kept := c.waiters[:0]
	for _, w := range c.waiters {
		if w.active {
			kept = append(kept, w)
		}
	}
	c.waiters = kept
}

func (c *ReplayClock) registerWaiter(d time.Duration) *replayWaiter {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	w := &replayWaiter{
		id:       c.nextID,
		deadline: c.mono + d,
		ch:       make(chan time.Time, 1),
		active:   true,
	}
	if d <= 0 {
		w.active = false
		w.ch <- c.now
		return w
	}
	c.waiters = append(c.waiters, w)
	c.notifyWaiterChangeLocked()
	return w
}

func (c *ReplayClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	w := c.registerWaiter(d)
	select {
	case <-ctx.Done():
		c.cancelWaiter(w)
		return ctx.Err()
	case <-w.ch:
		return nil
	}
}

func (c *ReplayClock) After(d time.Duration) <-chan time.Time {
	return c.registerWaiter(d).ch
}

func (c *ReplayClock) NewTimer(d time.Duration) ports.Timer {
	return &replayTimer{clock: c, waiter: c.registerWaiter(d)}
}

func (c *ReplayClock) cancelWaiter(w *replayWaiter) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	wasActive := w.active
	w.active = false
	if wasActive {
		c.compactWaitersLocked()
		c.notifyWaiterChangeLocked()
	}
	select {
	case <-w.ch:
	default:
	}
	return wasActive
}

func (t *replayTimer) C() <-chan time.Time { return t.waiter.ch }

func (t *replayTimer) Stop() bool {
	return t.clock.cancelWaiter(t.waiter)
}

func (t *replayTimer) Reset(d time.Duration) bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	wasActive := t.waiter.active
	select {
	case <-t.waiter.ch:
	default:
	}
	if d <= 0 {
		t.waiter.active = false
		t.waiter.ch <- t.clock.now
		t.clock.compactWaitersLocked()
		t.clock.notifyWaiterChangeLocked()
		return wasActive
	}
	t.waiter.deadline = t.clock.mono + d
	if !wasActive {
		t.waiter.active = true
		t.clock.waiters = append(t.clock.waiters, t.waiter)
		t.clock.notifyWaiterChangeLocked()
	}
	return wasActive
}
