package racepoint

import (
	"context"
	"sync"
)

type Point string

type ctxKey struct{}

type slot struct {
	point Point
	key   string
}

type Hooks struct {
	mu    sync.Mutex
	armed map[slot]func(context.Context)
	hits  map[slot]int
}

func With(ctx context.Context) (context.Context, *Hooks) {
	h := &Hooks{armed: map[slot]func(context.Context){}, hits: map[slot]int{}}
	return context.WithValue(ctx, ctxKey{}, h), h
}

func (h *Hooks) Arm(p Point, key string, f func(ctx context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.armed[slot{p, key}] = f
}

func (h *Hooks) Hits(p Point, key string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hits[slot{p, key}]
}

func Hit(ctx context.Context, p Point, key string) {
	h, _ := ctx.Value(ctxKey{}).(*Hooks)
	if h == nil {
		return
	}
	s := slot{p, key}
	h.mu.Lock()
	f := h.armed[s]
	delete(h.armed, s)
	h.hits[s]++
	h.mu.Unlock()
	if f != nil {
		f(ctx)
	}
}

type Gate struct {
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func NewGate() *Gate {
	return &Gate{reached: make(chan struct{}), release: make(chan struct{})}
}

func (g *Gate) Hold(context.Context) {
	g.once.Do(func() { close(g.reached) })
	<-g.release
}

func (g *Gate) Reached() <-chan struct{} { return g.reached }

func (g *Gate) Release() { close(g.release) }
