package runtime

import (
	"context"
	"sync"
)

type gate struct {
	sem  chan struct{}
	refs int
}

type gateTable[K comparable] struct {
	mu    sync.Mutex
	gates map[K]*gate
}

func newGateTable[K comparable]() *gateTable[K] {
	return &gateTable[K]{gates: map[K]*gate{}}
}

func (t *gateTable[K]) lock(ctx context.Context, key K) (func(), error) {
	t.mu.Lock()
	g, ok := t.gates[key]
	if !ok {
		g = &gate{sem: make(chan struct{}, 1)}
		t.gates[key] = g
	}
	g.refs++
	t.mu.Unlock()
	select {
	case g.sem <- struct{}{}:
	case <-ctx.Done():
		t.unref(key, g)
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-g.sem
			t.unref(key, g)
		})
	}, nil
}

func (t *gateTable[K]) unref(key K, g *gate) {
	t.mu.Lock()
	g.refs--
	if g.refs == 0 && t.gates[key] == g {
		delete(t.gates, key)
	}
	t.mu.Unlock()
}

func (t *gateTable[K]) size() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.gates)
}
