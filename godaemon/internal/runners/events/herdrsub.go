package events

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
)

const LocalHost = "local"

type Stream interface {
	Events() <-chan herdr.Event
	Close()
}

type Client interface {
	Subscribe(subscriptions []map[string]any) (Stream, error)
	PaneGet(paneID string) (*herdr.PaneInfo, error)
}

type Sessions interface {
	Client(ctx context.Context, host, session string) (Client, bool)
	SessionFor(ctx context.Context, host string) (string, bool)
	HostConnected(ctx context.Context, host string) bool
	ActiveRuns(ctx context.Context, host, pane, session, fallback string) (int, error)
}

type HerdrClient struct{ C *herdr.Client }

func (h HerdrClient) Subscribe(subscriptions []map[string]any) (Stream, error) {
	sub, err := h.C.Subscribe(subscriptions)
	if err != nil {
		return nil, err
	}
	return subStream{sub}, nil
}

func (h HerdrClient) PaneGet(paneID string) (*herdr.PaneInfo, error) {
	return h.C.PaneGet(paneID)
}

type subStream struct{ s *herdr.Subscription }

func (s subStream) Events() <-chan herdr.Event { return s.s.C }
func (s subStream) Close()                     { s.s.Close() }

func consume(ctx context.Context, stream Stream, handle func(herdr.Event)) {
	defer stream.Close()
	events := stream.Events()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			handle(ev)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func nextBackoff(delay time.Duration) time.Duration {
	return min(delay*2, messages.HerdrSubscribeMaxBackoff)
}

type PaneKey struct {
	Host    string
	Session string
	Pane    string
}

type task struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type Registry struct {
	mu       sync.Mutex
	global   map[[2]string]*task
	watchers map[PaneKey]*task
	gens     map[PaneKey]uint64
	nextGen  uint64
	seq      map[PaneKey]uint64
	nextSeq  uint64
	locks    map[PaneKey]*sync.Mutex
	live     map[*task]struct{}
	closing  bool
}

func NewRegistry() *Registry {
	return &Registry{
		global:   map[[2]string]*task{},
		watchers: map[PaneKey]*task{},
		gens:     map[PaneKey]uint64{},
		seq:      map[PaneKey]uint64{},
		locks:    map[PaneKey]*sync.Mutex{},
		live:     map[*task]struct{}{},
	}
}

func (r *Registry) PaneLock(key PaneKey) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.locks[key]
	if !ok {
		l = &sync.Mutex{}
		r.locks[key] = l
	}
	return l
}

func (r *Registry) NextStatusSeq(key PaneKey) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSeq++
	r.seq[key] = r.nextSeq
	return r.nextSeq
}

func (r *Registry) CurrentStatusSeq(key PaneKey) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.seq[key]
	return v, ok
}

func (r *Registry) SetStatusSeq(key PaneKey, v uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq[key] = v
}

func (r *Registry) ForgetPaneState(key PaneKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.seq, key)
	delete(r.locks, key)
}

func (r *Registry) forgetWatcher(key PaneKey, gen uint64, runEnded bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gens[key] != gen {
		return
	}
	delete(r.gens, key)
	delete(r.watchers, key)
	if runEnded {
		delete(r.seq, key)
		delete(r.locks, key)
	}
}

func (r *Registry) HasWatcher(key PaneKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.watchers[key]
	return ok
}

func (r *Registry) Unwatch(key PaneKey) {
	r.mu.Lock()
	t := r.watchers[key]
	delete(r.watchers, key)
	delete(r.gens, key)
	delete(r.seq, key)
	delete(r.locks, key)
	r.mu.Unlock()
	if t != nil {
		t.cancel()
	}
}

func (r *Registry) admitLocked(parent context.Context) (*task, context.Context, bool) {
	if r.closing {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	t := &task{cancel: cancel, done: make(chan struct{})}
	r.live[t] = struct{}{}
	return t, ctx, true
}

func (r *Registry) finish(t *task) {
	r.mu.Lock()
	delete(r.live, t)
	r.mu.Unlock()
	close(t.done)
}

func (r *Registry) StartGlobal(parent context.Context, host, session string, run func(ctx context.Context)) {
	key := [2]string{host, session}
	r.mu.Lock()
	t, ctx, ok := r.admitLocked(parent)
	if !ok {
		r.mu.Unlock()
		return
	}
	old := r.global[key]
	r.global[key] = t
	r.mu.Unlock()
	if old != nil {
		old.cancel()
		<-old.done
	}
	go func() {
		defer gosafe.Recover("events.Registry.StartGlobal")
		defer r.finish(t)
		run(ctx)
	}()
}

func (r *Registry) StopGlobal(host, session string) {
	key := [2]string{host, session}
	r.mu.Lock()
	t := r.global[key]
	delete(r.global, key)
	r.mu.Unlock()
	if t != nil {
		t.cancel()
		<-t.done
	}
}

func agentStatusEvent(pane string, info *herdr.PaneInfo) (herdr.Event, bool) {
	if info.AgentStatus == nil {
		return herdr.Event{}, false
	}
	data := map[string]any{"pane_id": pane, "agent_status": string(*info.AgentStatus)}
	if info.Agent != nil {
		data["agent"] = *info.Agent
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return herdr.Event{}, false
	}
	return herdr.Event{Event: "pane.agent_status_changed", Data: raw}, true
}

func (r *Registry) StopAll() {
	r.mu.Lock()
	r.closing = true
	clear(r.global)
	tasks := make([]*task, 0, len(r.live))
	for t := range r.live {
		tasks = append(tasks, t)
	}
	r.mu.Unlock()
	for _, t := range tasks {
		t.cancel()
	}
	for _, t := range tasks {
		<-t.done
	}
}
