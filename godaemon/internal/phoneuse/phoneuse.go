package phoneuse

import (
	"encoding/json"
	"sync"
	"time"
)

const (
	ActiveFor   = 3 * time.Minute
	Settle      = 30 * time.Second
	MessageType = "phone_use"
)

type Tracker struct {
	now func() time.Time

	mu      sync.Mutex
	started time.Time
	pages   map[*Page]time.Time
}

type Page struct{ t *Tracker }

type message struct {
	Type    string `json:"type"`
	Phone   bool   `json:"phone"`
	Visible bool   `json:"visible"`
	IdleMS  *int64 `json:"idle_ms"`
}

func New(now func() time.Time) *Tracker {
	return &Tracker{now: now, pages: map[*Page]time.Time{}}
}

func (t *Tracker) StartAt(at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.started = at
}

func (t *Tracker) Open() *Page {
	p := &Page{t: t}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pages[p] = time.Time{}
	return p
}

func (p *Page) Report(raw []byte) {
	var m message
	if json.Unmarshal(raw, &m) != nil || m.Type != MessageType || m.IdleMS == nil {
		return
	}
	var touched time.Time
	if idle := max(*m.IdleMS, 0); m.Phone && m.Visible && idle < ActiveFor.Milliseconds() {
		touched = p.t.now().Add(-time.Duration(idle) * time.Millisecond)
	}
	p.t.mu.Lock()
	defer p.t.mu.Unlock()
	if _, open := p.t.pages[p]; open {
		p.t.pages[p] = touched
	}
}

func (p *Page) Close() {
	p.t.mu.Lock()
	defer p.t.mu.Unlock()
	delete(p.t.pages, p)
}

func (t *Tracker) InUse() bool {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, touched := range t.pages {
		if !touched.IsZero() && now.Sub(touched) < ActiveFor {
			return true
		}
	}
	return false
}

func (t *Tracker) Blocks() bool {
	return !t.settled() || t.InUse()
}

func (t *Tracker) settled() bool {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.started.IsZero() && now.Sub(t.started) >= Settle
}
