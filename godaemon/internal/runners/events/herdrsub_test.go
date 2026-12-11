package events

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type step struct {
	err    error
	events []herdr.Event
	hold   bool
}

type fakeStream struct {
	ch chan herdr.Event
}

func (s *fakeStream) Events() <-chan herdr.Event { return s.ch }
func (s *fakeStream) Close()                     {}

type fakeClient struct {
	mu        sync.Mutex
	plan      []step
	subs      [][]map[string]any
	opened    chan *fakeStream
	pane      *herdr.PaneInfo
	paneErr   error
	paneCalls int
}

func newFakeClient(plan ...step) *fakeClient {
	return &fakeClient{plan: plan, opened: make(chan *fakeStream, 64)}
}

func (c *fakeClient) Subscribe(subs []map[string]any) (Stream, error) {
	c.mu.Lock()
	c.subs = append(c.subs, subs)
	var st step
	if len(c.plan) > 0 {
		st = c.plan[0]
		c.plan = c.plan[1:]
	} else {
		st = step{hold: true}
	}
	c.mu.Unlock()
	if st.err != nil {
		return nil, st.err
	}
	s := &fakeStream{ch: make(chan herdr.Event, len(st.events)+1)}
	for _, ev := range st.events {
		s.ch <- ev
	}
	if !st.hold {
		close(s.ch)
	}
	c.opened <- s
	return s, nil
}

func (c *fakeClient) PaneGet(string) (*herdr.PaneInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paneCalls++
	return c.pane, c.paneErr
}

func (c *fakeClient) paneReads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paneCalls
}

func (c *fakeClient) setPane(status string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := herdr.AgentStatus(status)
	c.pane = &herdr.PaneInfo{PaneID: "p", AgentStatus: &st}
}

func (c *fakeClient) subscriptions() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.subs)
}

type fakeSessions struct {
	mu        sync.Mutex
	client    Client
	hasClient bool
	session   string
	connected bool
	runs      []int
	runsErr   []error
	runCalls  int
}

func (f *fakeSessions) Client(context.Context, string, string) (Client, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.client, f.hasClient
}

func (f *fakeSessions) SessionFor(context.Context, string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.session, f.session != ""
}

func (f *fakeSessions) HostConnected(context.Context, string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeSessions) ActiveRuns(context.Context, string, string, string, string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.runCalls
	f.runCalls++
	var err error
	if i < len(f.runsErr) {
		err = f.runsErr[i]
	}
	n := 0
	if i < len(f.runs) {
		n = f.runs[i]
	} else if len(f.runs) > 0 {
		n = f.runs[len(f.runs)-1]
	}
	return n, err
}

type recHooks struct {
	mu          sync.Mutex
	connected   []bool
	established []bool
	handled     chan herdr.Event
	statuses    chan herdr.Event
}

func newRecHooks() *recHooks {
	return &recHooks{handled: make(chan herdr.Event, 64), statuses: make(chan herdr.Event, 64)}
}

func (h *recHooks) SetConnected(_ context.Context, _ Role, up bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.connected = append(h.connected, up)
}

func (h *recHooks) Established(_ context.Context, _, _ string, _ Role, recover bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.established = append(h.established, recover)
}

func (h *recHooks) Handle(_ context.Context, _, _ string, ev herdr.Event) {
	h.handled <- ev
}

func (h *recHooks) Status(_ context.Context, _, _ string, ev herdr.Event) {
	h.statuses <- ev
}

func (h *recHooks) snapshot() ([]bool, []bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]bool(nil), h.connected...), append([]bool(nil), h.established...)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func paneEvent(pane, status string) herdr.Event {
	raw, _ := json.Marshal(map[string]any{"pane_id": pane, "agent_status": status})
	return herdr.Event{Event: "pane.agent_status_changed", Data: raw}
}

func TestGlobalLoopHandsEventsToHooksAndResubscribesAfterADrop(t *testing.T) {
	first := paneEvent("p1", "working")
	client := newFakeClient(step{events: []herdr.Event{first}}, step{})
	sessions := &fakeSessions{client: client, hasClient: true}
	hooks := newRecHooks()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		GlobalLoop{Host: LocalHost, Session: "main", Role: Role{Main: true}, Sessions: sessions, Hooks: hooks}.Run(ctx)
	}()

	if got := <-hooks.handled; got.Event != first.Event {
		t.Fatalf("handled %q; want %q", got.Event, first.Event)
	}
	eventually(t, "second subscribe", func() bool { return client.subscriptions() == 2 })
	cancel()
	<-done

	connected, established := hooks.snapshot()
	if len(connected) < 3 || !connected[0] || connected[1] {
		t.Fatalf("connected transitions = %v; want up then down then up", connected)
	}
	if len(established) < 2 || established[1] != true {
		t.Fatalf("established recover flags = %v; want the second connection to recover once", established)
	}
}

func TestGlobalLoopStopsWhenItsHostOrSessionIsGone(t *testing.T) {
	client := newFakeClient()
	sessions := &fakeSessions{client: client, hasClient: false}
	hooks := newRecHooks()
	GlobalLoop{Host: LocalHost, Session: "gone", Sessions: sessions, Hooks: hooks}.Run(context.Background())
	if client.subscriptions() != 0 {
		t.Fatal("a loop without a client must not subscribe")
	}
}

func TestGlobalLoopYieldsWhenARemoteHostDisconnects(t *testing.T) {
	client := newFakeClient(step{}, step{})
	sessions := &fakeSessions{client: client, hasClient: true, connected: false}
	hooks := newRecHooks()
	done := make(chan struct{})
	go func() {
		defer close(done)
		GlobalLoop{Host: "m4p", Session: "s", Sessions: sessions, Hooks: hooks}.Run(context.Background())
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("a remote loop must return once its host is disconnected")
	}
	if client.subscriptions() != 1 {
		t.Fatalf("subscriptions = %d; want 1", client.subscriptions())
	}
}

func TestStartGlobalJoinsTheOldLoopBeforeItsReplacementStarts(t *testing.T) {
	r := NewRegistry()
	oldExited := make(chan struct{})
	started := make(chan struct{})
	r.StartGlobal(context.Background(), LocalHost, "s", func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		close(oldExited)
	})
	<-started
	replaced := make(chan struct{})
	r.StartGlobal(context.Background(), LocalHost, "s", func(ctx context.Context) {
		select {
		case <-oldExited:
		default:
			t.Error("the replacement started before the old loop exited")
		}
		close(replaced)
		<-ctx.Done()
	})
	<-replaced
	r.StopGlobal(LocalHost, "s")
}

func TestWatcherWhoseLivenessReadFailsKeepsWatchingUntilTheRunEnds(t *testing.T) {
	client := newFakeClient(step{}, step{}, step{})
	sessions := &fakeSessions{client: client, hasClient: true, session: "s", runs: []int{1, 1, 0}, runsErr: []error{errors.New("db down")}}
	hooks := newRecHooks()
	r := NewRegistry()
	key := PaneKey{Host: LocalHost, Session: "s", Pane: "p1"}
	r.SetStatusSeq(key, 7)
	r.WatchPane(context.Background(), PaneWatch{Key: key, Sessions: sessions, Hooks: hooks})

	eventually(t, "watcher to leave after the run ends", func() bool { return !r.HasWatcher(key) })
	if client.subscriptions() < 3 {
		t.Fatalf("subscriptions = %d; a failed read must not stop the watcher", client.subscriptions())
	}
	if _, ok := r.CurrentStatusSeq(key); ok {
		t.Fatal("the pane's status state must go with a watcher whose run ended")
	}
}

func TestWatcherThatLeavesBecauseTheHostIsUnreachableKeepsThePaneState(t *testing.T) {
	sessions := &fakeSessions{hasClient: false, session: "s"}
	r := NewRegistry()
	key := PaneKey{Host: LocalHost, Session: "s", Pane: "p1"}
	r.SetStatusSeq(key, 41)
	before := r.PaneLock(key)
	r.WatchPane(context.Background(), PaneWatch{Key: key, Sessions: sessions, Hooks: newRecHooks()})

	eventually(t, "watcher to leave without a client", func() bool { return !r.HasWatcher(key) })
	if seq, ok := r.CurrentStatusSeq(key); !ok || seq != 41 {
		t.Fatalf("status seq = %d, %v; want 41 kept while the run lives", seq, ok)
	}
	if r.PaneLock(key) != before {
		t.Fatal("the pane's status lock must not be replaced")
	}
}

func TestResubscribedWatcherCatchesUpOnTheStatusItMissed(t *testing.T) {
	client := newFakeClient(step{err: errors.New("refused")}, step{})
	blocked := herdr.StatusBlocked
	agent := "claude"
	client.pane = &herdr.PaneInfo{PaneID: "p1", Agent: &agent, AgentStatus: &blocked}
	sessions := &fakeSessions{client: client, hasClient: true, session: "s", runs: []int{1, 0}}
	hooks := newRecHooks()
	r := NewRegistry()
	key := PaneKey{Host: LocalHost, Session: "s", Pane: "p1"}
	r.WatchPane(context.Background(), PaneWatch{Key: key, Sessions: sessions, Hooks: hooks})

	select {
	case ev := <-hooks.statuses:
		var data map[string]any
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data["agent_status"] != "blocked" {
			t.Fatalf("resync status = %v; want blocked", data["agent_status"])
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a resubscribed watcher must re-read the pane's status")
	}
	eventually(t, "watcher to leave", func() bool { return !r.HasWatcher(key) })
}

func TestForgetWatcherClearsOnlyItsOwnGeneration(t *testing.T) {
	r := NewRegistry()
	key := PaneKey{Host: LocalHost, Session: "s", Pane: "self-exit"}
	r.SetStatusSeq(key, 5)
	r.PaneLock(key)
	r.mu.Lock()
	r.gens[key] = 7
	r.watchers[key] = &task{cancel: func() {}, done: make(chan struct{})}
	r.mu.Unlock()

	r.forgetWatcher(key, 7, true)
	if _, ok := r.CurrentStatusSeq(key); ok {
		t.Fatal("the status seq must be cleared when the watcher exits on its own")
	}
	if r.HasWatcher(key) {
		t.Fatal("the watcher entry must be removed")
	}

	r.SetStatusSeq(key, 9)
	r.mu.Lock()
	r.gens[key] = 8
	r.mu.Unlock()
	r.forgetWatcher(key, 7, true)
	if seq, ok := r.CurrentStatusSeq(key); !ok || seq != 9 {
		t.Fatal("a stale generation must not take a newer watcher's status state")
	}
}

func TestStatusSequenceNeverRepeatsAfterTheKeyIsForgotten(t *testing.T) {
	r := NewRegistry()
	key := PaneKey{Host: LocalHost, Session: "s", Pane: "p"}
	first := r.NextStatusSeq(key)
	r.ForgetPaneState(key)
	second := r.NextStatusSeq(key)
	if second <= first {
		t.Fatalf("seq after forget = %d; want > %d so a stale replay never matches", second, first)
	}
}

type slowExitSessions struct {
	Sessions
	left atomic.Int32
}

func (s *slowExitSessions) Client(ctx context.Context, _, _ string) (Client, bool) {
	<-ctx.Done()
	time.Sleep(100 * time.Millisecond)
	s.left.Add(1)
	return nil, false
}

func TestStopAllReturnsOnlyAfterEveryGlobalLoopAndPaneWatcherHasReturned(t *testing.T) {
	r := NewRegistry()
	var globals atomic.Int32
	slowGlobal := func(ctx context.Context) {
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond)
		globals.Add(1)
	}
	r.StartGlobal(context.Background(), LocalHost, "s", slowGlobal)
	r.StartGlobal(context.Background(), "m4p", "s", slowGlobal)
	sessions := &slowExitSessions{}
	for _, pane := range []string{"p1", "p2"} {
		r.WatchPane(context.Background(), PaneWatch{Key: PaneKey{Host: LocalHost, Session: "s", Pane: pane}, Sessions: sessions, Hooks: newRecHooks()})
	}
	r.StopAll()
	if g, w := globals.Load(), sessions.left.Load(); g != 2 || w != 2 {
		t.Fatalf("StopAll returned with %d/2 global loops and %d/2 pane watchers finished", g, w)
	}
}

type exitGate struct {
	cancelled chan struct{}
	release   chan struct{}
	exited    atomic.Bool
}

func newExitGate() *exitGate {
	return &exitGate{cancelled: make(chan struct{}, 1), release: make(chan struct{})}
}

func (g *exitGate) hold(ctx context.Context) {
	<-ctx.Done()
	g.cancelled <- struct{}{}
	<-g.release
	g.exited.Store(true)
}

func (g *exitGate) stopAllWaits(t *testing.T, r *Registry, stop func()) {
	t.Helper()
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	<-g.cancelled
	result := make(chan bool, 1)
	go func() {
		r.StopAll()
		result <- g.exited.Load()
	}()
	time.Sleep(50 * time.Millisecond)
	close(g.release)
	if !<-result {
		t.Fatal("StopAll returned while a task cancelled by a concurrent stop had not exited yet")
	}
	<-stopped
}

type gatedSessions struct {
	Sessions
	gate *exitGate
}

func (s *gatedSessions) Client(ctx context.Context, _, _ string) (Client, bool) {
	s.gate.hold(ctx)
	return nil, false
}

func TestStopAllWaitsForAGlobalLoopAConcurrentStopGlobalIsStillDraining(t *testing.T) {
	r := NewRegistry()
	g := newExitGate()
	r.StartGlobal(context.Background(), LocalHost, "s", g.hold)
	g.stopAllWaits(t, r, func() { r.StopGlobal(LocalHost, "s") })

	var late atomic.Bool
	r.StartGlobal(context.Background(), LocalHost, "s2", func(context.Context) { late.Store(true) })
	time.Sleep(20 * time.Millisecond)
	if late.Load() {
		t.Fatal("StartGlobal after StopAll must not start a new loop")
	}
}

func TestStopAllWaitsForAPaneWatcherAConcurrentUnwatchIsStillDraining(t *testing.T) {
	r := NewRegistry()
	g := newExitGate()
	key := PaneKey{Host: LocalHost, Session: "s", Pane: "p"}
	r.WatchPane(context.Background(), PaneWatch{Key: key, Sessions: &gatedSessions{gate: g}, Hooks: newRecHooks()})
	g.stopAllWaits(t, r, func() { r.Unwatch(key) })

	late := PaneKey{Host: LocalHost, Session: "s", Pane: "late"}
	r.WatchPane(context.Background(), PaneWatch{Key: late, Sessions: &slowExitSessions{}, Hooks: newRecHooks()})
	if r.HasWatcher(late) {
		t.Fatal("WatchPane after StopAll must not register a new watcher")
	}
}

func (r *Registry) liveCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.live)
}

func awaitNoLiveTasks(t *testing.T, r *Registry, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for r.liveCount() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d finished tasks are still tracked", what, r.liveCount())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFinishedTasksLeaveTheTrackingSetSoPaneWatchersDoNotPileUp(t *testing.T) {
	r := NewRegistry()
	for i := range 20 {
		key := PaneKey{Host: LocalHost, Session: "s", Pane: "gone-" + strconv.Itoa(i)}
		r.WatchPane(context.Background(), PaneWatch{Key: key, Sessions: &fakeSessions{}, Hooks: newRecHooks()})
	}
	awaitNoLiveTasks(t, r, "pane watchers whose host went away")

	key := PaneKey{Host: LocalHost, Session: "s", Pane: "p"}
	r.WatchPane(context.Background(), PaneWatch{Key: key, Sessions: &slowExitSessions{}, Hooks: newRecHooks()})
	r.Unwatch(key)
	r.StartGlobal(context.Background(), LocalHost, "s", func(ctx context.Context) { <-ctx.Done() })
	r.StartGlobal(context.Background(), LocalHost, "s", func(ctx context.Context) { <-ctx.Done() })
	r.StopGlobal(LocalHost, "s")
	awaitNoLiveTasks(t, r, "Unwatch, a replaced global loop and StopGlobal")
}
