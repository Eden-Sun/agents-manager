package poller

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Generation = uint64

type GenTimers struct {
	mu   sync.Mutex
	next atomic.Uint64
	gens map[ports.RunID]Generation
}

func NewGenTimers() *GenTimers {
	return &GenTimers{gens: map[ports.RunID]Generation{}}
}

func (t *GenTimers) Arm(run ports.RunID) Generation {
	t.mu.Lock()
	defer t.mu.Unlock()
	gen := t.next.Add(1)
	t.gens[run] = gen
	return gen
}

func (t *GenTimers) Current(run ports.RunID, gen Generation) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	got, ok := t.gens[run]
	return ok && got == gen
}

func (t *GenTimers) Finish(run ports.RunID, gen Generation) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if got, ok := t.gens[run]; ok && got == gen {
		delete(t.gens, run)
	}
}

func (t *GenTimers) Cancel(run ports.RunID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.gens, run)
}

func (t *GenTimers) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.gens)
}

type StallTimers = GenTimers

type FallbackTimers = GenTimers

type ProgressEmitted struct {
	mu   sync.Mutex
	last map[ports.RunID]ports.MonoTime
}

func NewProgressEmitted() *ProgressEmitted {
	return &ProgressEmitted{last: map[ports.RunID]ports.MonoTime{}}
}

func (p *ProgressEmitted) Allow(clock ports.Clock, run ports.RunID, force bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	var since *time.Duration
	if at, ok := p.last[run]; ok {
		d := clock.Since(at)
		since = &d
	}
	if !ProgressDue(since, force) {
		return false
	}
	p.last[run] = clock.MonoNow()
	for id, at := range p.last {
		if clock.Since(at) >= ProgressStale {
			delete(p.last, id)
		}
	}
	return true
}

func (p *ProgressEmitted) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.last)
}

type pollerEntry struct {
	gen    uint64
	cancel context.CancelFunc
	ctx    context.Context
}

type ProgressPollers struct {
	mu      sync.Mutex
	next    uint64
	entries map[ports.RunID]*pollerEntry
}

func NewProgressPollers() *ProgressPollers {
	return &ProgressPollers{entries: map[ports.RunID]*pollerEntry{}}
}

func (p *ProgressPollers) Replace(run ports.RunID) (context.Context, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if old, ok := p.entries[run]; ok {
		old.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.next++
	p.entries[run] = &pollerEntry{gen: p.next, cancel: cancel, ctx: ctx}
	return ctx, p.next
}

func (p *ProgressPollers) Finish(run ports.RunID, gen uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.entries[run]; ok && e.gen == gen {
		e.cancel()
		delete(p.entries, run)
	}
}

func (p *ProgressPollers) Has(run ports.RunID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.entries[run]
	return ok
}

func (p *ProgressPollers) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}
