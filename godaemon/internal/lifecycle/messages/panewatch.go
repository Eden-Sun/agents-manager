package messages

import (
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PaneKey struct {
	Host    ports.HostID
	Session ports.SessionID
	Pane    string
}

type paneWatcher struct {
	generation uint64
	cancel     func()
}

type PaneWatches struct {
	mu         sync.Mutex
	generation uint64
	statusNext uint64
	watchers   map[PaneKey]paneWatcher
	statusSeq  map[PaneKey]uint64
	locks      map[PaneKey]*appstate.Mutex
}

func NewPaneWatches() *PaneWatches {
	return &PaneWatches{
		watchers:  make(map[PaneKey]paneWatcher),
		statusSeq: make(map[PaneKey]uint64),
		locks:     make(map[PaneKey]*appstate.Mutex),
	}
}

func (p *PaneWatches) Register(key PaneKey, cancel func()) (uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.watchers[key]; ok {
		return 0, false
	}
	p.generation++
	p.watchers[key] = paneWatcher{generation: p.generation, cancel: cancel}
	return p.generation, true
}

func (p *PaneWatches) Watching(key PaneKey) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.watchers[key]
	return ok
}

func (p *PaneWatches) Forget(key PaneKey, generation uint64, runEnded bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w, ok := p.watchers[key]; !ok || w.generation != generation {
		return
	}
	delete(p.watchers, key)
	if runEnded {
		p.forgetStatusLocked(key)
	}
}

func (p *PaneWatches) Unwatch(key PaneKey) {
	if cancel := p.remove(key); cancel != nil {
		cancel()
	}
}

func (p *PaneWatches) remove(key PaneKey) func() {
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.watchers[key]
	delete(p.watchers, key)
	p.forgetStatusLocked(key)
	return w.cancel
}

func (p *PaneWatches) NextStatusSeq(key PaneKey) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statusNext++
	p.statusSeq[key] = p.statusNext
	return p.statusNext
}

func (p *PaneWatches) IsLatestStatus(key PaneKey, seq uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.statusSeq[key]
	return ok && cur == seq
}

func (p *PaneWatches) StatusLock(key PaneKey) *appstate.Mutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.locks[key]
	if !ok {
		l = appstate.NewMutex()
		p.locks[key] = l
	}
	return l
}

func (p *PaneWatches) ForgetStatusState(key PaneKey) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.forgetStatusLocked(key)
}

func (p *PaneWatches) forgetStatusLocked(key PaneKey) {
	delete(p.statusSeq, key)
	delete(p.locks, key)
}
