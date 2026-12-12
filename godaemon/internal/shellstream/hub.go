package shellstream

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type Source interface {
	ObserveCmd(ctx context.Context, host, paneID string, cols, rows uint32) (herdr.ObserveCmd, error)
	ReadQuick(ctx context.Context, host, paneID string, lines uint32) (string, error)
	GeometryChecked(ctx context.Context, host, paneID string) (cols, rows *uint32, err error)
}

type observer interface {
	Next() (herdr.ObserveMsg, bool)
	Close()
}

type Options struct {
	Source       Source
	Background   context.Context
	StartObserve func(herdr.ObserveCmd) (observer, error)
	Now          func() time.Time
	Sleep        func(ctx context.Context, d time.Duration) bool
	Warn         func(msg string, args ...any)
}

type Key struct {
	Host   string
	PaneID string
	Cols   uint32
	Rows   uint32
}

type event struct {
	frame *Frame
	code  string
}

type entry struct {
	key         Key
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	subs        map[*sub]struct{}
	replay      []*Frame
	replayBytes int
	seq         uint64
	wake        chan struct{}
}

type Hub struct {
	o         Options
	mu        sync.Mutex
	entries   map[Key]*entry
	coolMu    sync.Mutex
	cooldowns map[string]time.Time
}

func NewHub(o Options) *Hub {
	if o.Background == nil {
		o.Background = context.Background()
	}
	if o.StartObserve == nil {
		o.StartObserve = func(c herdr.ObserveCmd) (observer, error) { return herdr.StartObserve(c) }
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = sleepCtx
	}
	if o.Warn == nil {
		o.Warn = func(string, ...any) {}
	}
	return &Hub{o: o, entries: map[Key]*entry{}, cooldowns: map[string]time.Time{}}
}

func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (h *Hub) Wake(host, paneID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, e := range h.entries {
		if k.Host == host && k.PaneID == paneID {
			notify(e.wake)
		}
	}
}

type joined struct {
	replay []*Frame
	sub    *sub
	entry  *entry
	spawn  bool
}

func (h *Hub) newEntry(k Key) *entry {
	ctx, cancel := context.WithCancel(h.o.Background)
	return &entry{key: k, ctx: ctx, cancel: cancel, done: make(chan struct{}), subs: map[*sub]struct{}{}, wake: make(chan struct{}, 1)}
}

func (h *Hub) join(k Key) joined {
	h.mu.Lock()
	defer h.mu.Unlock()
	e, ok := h.entries[k]
	if !ok {
		e = h.newEntry(k)
		h.entries[k] = e
	}
	s := &sub{hub: h, owner: e, signal: make(chan struct{}, 1)}
	e.subs[s] = struct{}{}
	notify(e.wake)
	return joined{replay: append([]*Frame(nil), e.replay...), sub: s, entry: e, spawn: !ok}
}

func (h *Hub) attach(k Key) joined {
	j := h.join(k)
	if j.spawn {
		go func() {
			defer gosafe.Recover("shellstream.Hub.attach")
			defer close(j.entry.done)
			h.run(j.entry)
		}()
	}
	return j
}

func (h *Hub) dropLocked(e *entry) {
	if cur, ok := h.entries[e.key]; ok && cur == e {
		delete(h.entries, e.key)
	}
	e.cancel()
}

func (h *Hub) publish(e *entry, body Body) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.publishLocked(e, body)
}

func (h *Hub) publishLocked(e *entry, body Body) bool {
	f := &Frame{Seq: e.seq + 1, Body: body}
	if f.isFull() {
		e.replay, e.replayBytes = nil, 0
	} else if len(e.replay) == 0 {
		return false
	}
	e.seq = f.Seq
	e.replayBytes += f.size()
	e.replay = append(e.replay, f)
	over := len(e.replay) > replayMaxFrames || e.replayBytes > replayMaxBytes
	for s := range e.subs {
		s.push(event{frame: f}, false)
	}
	return over
}

func (h *Hub) replayOf(e *entry) []*Frame {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*Frame(nil), e.replay...)
}

func (h *Hub) keepAlive(e *entry) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(e.subs) > 0 {
		return true
	}
	h.dropLocked(e)
	return false
}

func (h *Hub) fail(e *entry, code string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(e)
	for s := range e.subs {
		s.push(event{code: code}, true)
	}
}

func (h *Hub) shutdown(e *entry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(e)
	for s := range e.subs {
		s.closed = true
		notify(s.signal)
	}
}

func (h *Hub) failOrStop(e *entry, err error) {
	if e.ctx.Err() != nil {
		h.shutdown(e)
		return
	}
	h.fail(e, ErrorCode(err))
}

func (h *Hub) cooling(host string) bool {
	h.coolMu.Lock()
	defer h.coolMu.Unlock()
	now := h.o.Now()
	for k, until := range h.cooldowns {
		if !now.Before(until) {
			delete(h.cooldowns, k)
		}
	}
	_, ok := h.cooldowns[host]
	return ok
}

func (h *Hub) startCooldown(host string) {
	h.coolMu.Lock()
	defer h.coolMu.Unlock()
	h.cooldowns[host] = h.o.Now().Add(observeCooldown)
}

type recvStatus int

const (
	recvEvent recvStatus = iota
	recvLagged
	recvClosed
)

type sub struct {
	hub    *Hub
	owner  *entry
	signal chan struct{}
	q      []event
	lagged bool
	closed bool
}

func (s *sub) push(ev event, last bool) {
	if s.closed {
		return
	}
	if len(s.q) >= broadcastCap {
		s.q = s.q[1:]
		s.lagged = true
	}
	s.q = append(s.q, ev)
	s.closed = last
	notify(s.signal)
}

func (s *sub) poll() (event, recvStatus, bool) {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	if s.lagged {
		s.lagged = false
		return event{}, recvLagged, true
	}
	if len(s.q) > 0 {
		ev := s.q[0]
		s.q = s.q[1:]
		return ev, recvEvent, true
	}
	if s.closed {
		return event{}, recvClosed, true
	}
	return event{}, 0, false
}

func (s *sub) leave() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	delete(s.owner.subs, s)
	s.closed = true
	if len(s.owner.subs) == 0 {
		s.hub.dropLocked(s.owner)
	}
}

func (h *Hub) Watching(k Key) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.entries[k]
	return ok
}
