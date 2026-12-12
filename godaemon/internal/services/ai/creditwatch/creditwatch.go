package creditwatch

import (
	"sync"
	"time"
)

const (
	ProviderOpenAI     = "openai"
	ProviderAnthropic  = "anthropic"
	ProviderGemini     = "gemini"
)

type Watcher struct {
	mu      sync.Mutex
	since   map[string]*time.Time
	now     func() time.Time
	OnFirst func(provider string)
}

func New() *Watcher {
	return &Watcher{since: map[string]*time.Time{}, now: time.Now}
}

var Default = New()

func (w *Watcher) Record(provider string) bool {
	w.mu.Lock()
	if w.since == nil {
		w.since = map[string]*time.Time{}
	}
	if w.since[provider] != nil {
		w.mu.Unlock()
		return false
	}
	t := w.now()
	w.since[provider] = &t
	cb := w.OnFirst
	w.mu.Unlock()
	if cb != nil {
		cb(provider)
	}
	return true
}

func (w *Watcher) Clear(provider string) {
	w.mu.Lock()
	delete(w.since, provider)
	w.mu.Unlock()
}

func (w *Watcher) Snapshot(provider string) *time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.since[provider]
	if t == nil {
		return nil
	}
	got := *t
	return &got
}

func RecordExhausted(provider string) bool { return Default.Record(provider) }

func RecordSuccess(provider string) { Default.Clear(provider) }

func Clear(provider string) { Default.Clear(provider) }

func Since(provider string) *time.Time { return Default.Snapshot(provider) }
