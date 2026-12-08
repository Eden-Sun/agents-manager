package appstate

import "sync"

type TimerGens struct {
	mu   sync.Mutex
	next uint64
	gens map[string]uint64
}

func NewTimerGens() *TimerGens {
	return &TimerGens{gens: make(map[string]uint64)}
}

func (t *TimerGens) Arm(key string) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.next++
	t.gens[key] = t.next
	return t.next
}

func (t *TimerGens) Current(key string) (uint64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	gen, ok := t.gens[key]
	return gen, ok
}

func (t *TimerGens) IsCurrent(key string, gen uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	cur, ok := t.gens[key]
	return ok && cur == gen
}

func (t *TimerGens) Cancel(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.gens, key)
}

func (t *TimerGens) Finish(key string, gen uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if cur, ok := t.gens[key]; ok && cur == gen {
		delete(t.gens, key)
	}
}

func (t *TimerGens) Set(key string, gen uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gens[key] = gen
	if gen > t.next {
		t.next = gen
	}
}
