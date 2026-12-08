package keepwarm

import (
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	WindowMin   = 60 * time.Second
	WindowMax   = 15 * time.Minute
	WindowGrace = 20 * time.Second
	WindowEcho  = 15 * time.Minute
)

type window struct {
	opened ports.MonoTime
	closed *ports.MonoTime
}

func after(t ports.MonoTime, d time.Duration) ports.MonoTime { return t + ports.MonoTime(d) }

func (w window) end() ports.MonoTime {
	end := after(w.opened, WindowMax)
	if w.closed != nil {
		end = min(end, after(*w.closed, WindowGrace))
	}
	return end
}

type Windows struct {
	clock ports.Clock
	mu    sync.Mutex
	byRun map[string]window
}

func NewWindows(clock ports.Clock) *Windows {
	return &Windows{clock: clock, byRun: map[string]window{}}
}

func (w *Windows) get(runID string) (window, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v, ok := w.byRun[runID]
	return v, ok
}

func (w *Windows) has(runID string) bool {
	_, ok := w.get(runID)
	return ok
}

func (w *Windows) WindowOpen(runID string) bool {
	v, ok := w.get(runID)
	if !ok {
		return false
	}
	now := w.clock.MonoNow()
	return now >= v.opened && now < v.end()
}

func (w *Windows) EchoOpen(runID string) bool {
	v, ok := w.get(runID)
	if !ok {
		return false
	}
	now, end := w.clock.MonoNow(), v.end()
	return now >= end && now < after(end, WindowEcho)
}

func (w *Windows) Open(runID string) {
	now := w.clock.MonoNow()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.byRun[runID] = window{opened: now}
}

func (w *Windows) Drop(runID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.byRun, runID)
}

func (w *Windows) Settle(runID string, idleAndQuiet bool) {
	now := w.clock.MonoNow()
	w.mu.Lock()
	defer w.mu.Unlock()
	v, ok := w.byRun[runID]
	if !ok {
		return
	}
	if idleAndQuiet && v.closed == nil && now >= after(v.opened, WindowMin) {
		v.closed = &now
		w.byRun[runID] = v
	}
	if now >= after(v.end(), WindowEcho) {
		delete(w.byRun, runID)
	}
}

func (w *Windows) RetainRuns(active []string) {
	keep := make(map[string]bool, len(active))
	for _, id := range active {
		keep[id] = true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for id := range w.byRun {
		if !keep[id] {
			delete(w.byRun, id)
		}
	}
}

func (w *Windows) restored(openedAgo time.Duration, closedAgo *time.Duration) window {
	now := w.clock.MonoNow()
	v := window{opened: after(now, -openedAgo)}
	if closedAgo != nil {
		c := after(now, -*closedAgo)
		v.closed = &c
	}
	return v
}

func (w *Windows) put(restored map[string]window) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, v := range restored {
		w.byRun[id] = v
	}
}
