package poller

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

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
