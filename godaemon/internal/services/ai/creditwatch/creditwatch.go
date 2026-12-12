package creditwatch

import (
	"sync"
	"time"
)

type Watcher struct {
	mu      sync.Mutex
	since   *time.Time
	now     func() time.Time
	OnFirst func()
}

func New() *Watcher {
	return &Watcher{now: time.Now}
}

var Default = New()

func (w *Watcher) Record() bool {
	w.mu.Lock()
	if w.since != nil {
		w.mu.Unlock()
		return false
	}
	t := w.now()
	w.since = &t
	cb := w.OnFirst
	w.mu.Unlock()
	if cb != nil {
		cb()
	}
	return true
}

func (w *Watcher) Clear() {
	w.mu.Lock()
	w.since = nil
	w.mu.Unlock()
}

func (w *Watcher) Snapshot() *time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.since == nil {
		return nil
	}
	t := *w.since
	return &t
}

func RecordExhausted() bool { return Default.Record() }

func RecordSuccess() { Default.Clear() }

func Clear() { Default.Clear() }

func Since() *time.Time { return Default.Snapshot() }
