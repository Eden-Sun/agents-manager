package portal

import (
	"sync"
	"time"
)

type limitKey struct{ bot, bucket string }

type Limits struct {
	mu   sync.Mutex
	hits map[limitKey][]time.Time
}

func (l *Limits) Take(bot, bucket string, max int, window time.Duration) (uint64, bool) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[limitKey][]time.Time{}
	}
	k := limitKey{bot, bucket}
	q := l.hits[k]
	for len(q) > 0 && now.Sub(q[0]) >= window {
		q = q[1:]
	}
	if len(q) >= max {
		wait := window
		if len(q) > 0 {
			wait = max64(window-now.Sub(q[0]), 0)
		}
		l.hits[k] = q
		return uint64(max64(wait/time.Second, 1)), true
	}
	l.hits[k] = append(q, now)
	return 0, false
}

func max64(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

type PerShareSlots struct {
	max    int
	mu     sync.Mutex
	active map[string]int
}

func NewPerShareSlots(max int) *PerShareSlots {
	return &PerShareSlots{max: max, active: map[string]int{}}
}

type PerSharePermit struct {
	owner *PerShareSlots
	bot   string
	once  sync.Once
}

func (s *PerShareSlots) TryAcquire(bot string) (*PerSharePermit, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[bot] >= s.max {
		return nil, false
	}
	s.active[bot]++
	return &PerSharePermit{owner: s, bot: bot}, true
}

func (s *PerShareSlots) Active(bot string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[bot]
}

func (s *PerShareSlots) Keys() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.active)
}

func (p *PerSharePermit) Release() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		p.owner.mu.Lock()
		defer p.owner.mu.Unlock()
		if n, ok := p.owner.active[p.bot]; ok {
			if n <= 1 {
				delete(p.owner.active, p.bot)
			} else {
				p.owner.active[p.bot] = n - 1
			}
		}
	})
}

type Semaphore struct {
	ch chan struct{}
}

func NewSemaphore(n int) *Semaphore { return &Semaphore{ch: make(chan struct{}, n)} }

type Permit struct {
	s    *Semaphore
	once sync.Once
}

func (s *Semaphore) TryAcquire() (*Permit, bool) {
	select {
	case s.ch <- struct{}{}:
		return &Permit{s: s}, true
	default:
		return nil, false
	}
}

func (s *Semaphore) InUse() int { return len(s.ch) }

func (p *Permit) Release() {
	if p == nil {
		return
	}
	p.once.Do(func() { <-p.s.ch })
}
