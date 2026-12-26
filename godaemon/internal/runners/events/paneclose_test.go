package events

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type fakeCloseStore struct {
	mu        sync.Mutex
	runs      map[string]*db.Run
	paneRun   map[string]string
	botsOn    []string
	botRun    map[string]string
	child     map[string]bool
	lookupErr error
	liveErr   error
	runErr    error
	clearErr  error
	binding   string
	lookupN   int
	liveN     int
	clearN    int
}

func newFakeCloseStore() *fakeCloseStore {
	return &fakeCloseStore{runs: map[string]*db.Run{}, paneRun: map[string]string{}, botRun: map[string]string{}, child: map[string]bool{}}
}

func (f *fakeCloseStore) addRun(id, bot, pane, workspace string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[id] = &db.Run{ID: id, BotID: bot, State: "running", AgentStatus: "idle", WorkspaceID: ptr(workspace)}
	f.paneRun[pane] = id
	f.botRun[bot] = id
	f.botsOn = append(f.botsOn, bot)
}

func (f *fakeCloseStore) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeCloseStore) state(runID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[runID].State
}

func (f *fakeCloseStore) counts() (lookups, lives, clears int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookupN, f.liveN, f.clearN
}

func (f *fakeCloseStore) boundTo() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.binding
}

func (f *fakeCloseStore) ActiveRunsForPane(_ context.Context, _, pane, _, _ string) ([]db.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookupN++
	if f.lookupErr != nil {
		return nil, f.lookupErr
	}
	id, ok := f.paneRun[pane]
	if !ok || f.runs[id].State == "exited" {
		return nil, nil
	}
	return []db.Run{*f.runs[id]}, nil
}

func (f *fakeCloseStore) LiveBotsOnHost(context.Context, string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.liveN++
	if f.liveErr != nil {
		return nil, f.liveErr
	}
	return append([]string(nil), f.botsOn...), nil
}

func (f *fakeCloseStore) ActiveRun(_ context.Context, bot string) (*db.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runErr != nil {
		return nil, f.runErr
	}
	id, ok := f.botRun[bot]
	if !ok || f.runs[id].State == "exited" {
		return nil, nil
	}
	c := *f.runs[id]
	return &c, nil
}

func (f *fakeCloseStore) BotIsChild(_ context.Context, bot string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.child[bot], nil
}

func (f *fakeCloseStore) ClearWorkspaceBinding(_ context.Context, _, ws string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clearN++
	if f.clearErr != nil {
		return f.clearErr
	}
	if f.binding == ws {
		f.binding = ""
	}
	return nil
}

type fakeExiter struct {
	store   *fakeCloseStore
	refused bool
	mu      sync.Mutex
	calls   int
}

func (e *fakeExiter) MarkRunExited(_ context.Context, runID, _ string) bool {
	e.mu.Lock()
	e.calls++
	refused := e.refused
	e.mu.Unlock()
	if refused {
		return true
	}
	e.store.set(func() { e.store.runs[runID].State = "exited" })
	return false
}

func (e *fakeExiter) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

type fakeProjects struct {
	mu sync.Mutex
	n  int
}

func (p *fakeProjects) ProjectChanged(context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
}

func (p *fakeProjects) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

type fakeReconciler struct {
	mu    sync.Mutex
	hosts []string
}

func (r *fakeReconciler) ReconcileHost(_ context.Context, host string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hosts = append(r.hosts, host)
	return nil
}

func (r *fakeReconciler) reconciled() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.hosts...)
}

type fixedRunSessions string

func (f fixedRunSessions) SessionForRun(context.Context, string) (string, bool) {
	return string(f), true
}

type closeEnv struct {
	t        *testing.T
	store    *fakeCloseStore
	exits    *fakeExiter
	projects *fakeProjects
	recon    *fakeReconciler
	reg      *Registry
	bg       *appstate.Background
	h        *CloseHandler
}

func newCloseEnv(t *testing.T) *closeEnv {
	t.Helper()
	store := newFakeCloseStore()
	exits := &fakeExiter{store: store}
	projects := &fakeProjects{}
	recon := &fakeReconciler{}
	reg := NewRegistry()
	bg := appstate.NewBackground()
	t.Cleanup(bg.Stop)
	h, err := NewCloseHandler(CloseDeps{
		Registry:  reg,
		Store:     store,
		Sessions:  &fakeSessions{session: "s"},
		Runs:      fixedRunSessions("s"),
		Exits:     exits,
		Projects:  projects,
		Reconcile: recon,
		Tasks:     bg,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.delays = fastDelays(200, 5*time.Millisecond)
	h.reconcileDelay = time.Millisecond
	return &closeEnv{t: t, store: store, exits: exits, projects: projects, recon: recon, reg: reg, bg: bg, h: h}
}

func fastDelays(n int, d time.Duration) []time.Duration {
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = d
	}
	return out
}

func closeEvent(event, key, value string) herdr.Event {
	raw, _ := json.Marshal(map[string]any{key: value})
	return herdr.Event{Event: event, Data: raw}
}

func (e *closeEnv) closePane(pane string) {
	e.h.HandleGlobal(context.Background(), LocalHost, "s", closeEvent("pane.closed", "pane_id", pane))
}

func (e *closeEnv) closeWorkspace(ws string) {
	e.h.HandleGlobal(context.Background(), LocalHost, "s", closeEvent("workspace.closed", "workspace_id", ws))
}

func (e *closeEnv) plantWatcher(pane string) PaneKey {
	key := PaneKey{Host: LocalHost, Session: "s", Pane: pane}
	done := make(chan struct{})
	close(done)
	e.reg.mu.Lock()
	defer e.reg.mu.Unlock()
	e.reg.watchers[key] = &task{cancel: func() {}, done: done}
	return key
}

func (e *closeEnv) watching(key PaneKey) bool {
	return e.reg.HasWatcher(key)
}

func (e *closeEnv) paneStateKnown(key PaneKey) bool {
	e.reg.mu.Lock()
	_, seq := e.reg.seq[key]
	e.reg.mu.Unlock()
	return seq || e.reg.PaneLockCount() > 0
}

func TestAPaneCloseWhoseRunLookupFailsIsRetriedAndKeepsTheWatcher(t *testing.T) {
	e := newCloseEnv(t)
	e.store.addRun("r1", "b1", "p1", "ws-1")
	key := e.plantWatcher("p1")
	e.store.set(func() { e.store.lookupErr = errors.New("runs unreadable") })
	e.closePane("p1")
	eventually(t, "the failed lookup to be attempted", func() bool {
		lookups, _, _ := e.store.counts()
		return lookups >= 1
	})
	if !e.watching(key) || e.store.state("r1") != "running" {
		t.Fatal("a failed run lookup must keep the watcher and leave the run alone")
	}
	e.store.set(func() { e.store.lookupErr = nil })
	eventually(t, "the retried pane close to finish", func() bool {
		return e.store.state("r1") == "exited" && !e.watching(key)
	})
}

func TestAPaneCloseThatCannotRecordItsExitKeepsTheWatcherUntilItCan(t *testing.T) {
	e := newCloseEnv(t)
	e.store.addRun("r1", "b1", "p1", "ws-1")
	key := e.plantWatcher("p1")
	e.exits.refused = true
	e.closePane("p1")
	eventually(t, "the refused exit to be attempted", func() bool { return e.exits.callCount() >= 1 })
	if !e.watching(key) {
		t.Fatal("an exit that was not recorded must keep the watcher")
	}
	e.exits.mu.Lock()
	e.exits.refused = false
	e.exits.mu.Unlock()
	eventually(t, "the retried exit to land", func() bool {
		return e.store.state("r1") == "exited" && !e.watching(key)
	})
}

func TestAClosedPaneLeavesNothingBehindInTheRegistry(t *testing.T) {
	e := newCloseEnv(t)
	e.store.addRun("r1", "b1", "p1", "ws-1")
	key := e.plantWatcher("p1")
	e.reg.NextStatusSeq(key)
	e.reg.LockPane(key)()
	e.closePane("p1")
	eventually(t, "the closed pane to be forgotten", func() bool {
		return e.store.state("r1") == "exited" && !e.watching(key) && !e.paneStateKnown(key) && e.reg.PaneLockCount() == 0
	})
}

func TestAWorkspaceCloseWhoseReadsFailIsRetriedUntilItConverges(t *testing.T) {
	e := newCloseEnv(t)
	e.store.addRun("r1", "b1", "p1", "ws-1")
	e.store.addRun("r2", "b2", "p2", "ws-2")
	e.store.set(func() {
		e.store.binding = "ws-1"
		e.store.liveErr = errors.New("database is locked")
	})
	e.closeWorkspace("ws-1")
	eventually(t, "the failed bot read to be attempted", func() bool {
		_, lives, _ := e.store.counts()
		return lives >= 1
	})
	if e.store.state("r1") != "running" {
		t.Fatal("a run must not be exited while its bots cannot be read")
	}
	e.store.set(func() { e.store.liveErr = nil })
	eventually(t, "the retried workspace close to converge", func() bool {
		return e.store.state("r1") == "exited" && e.store.boundTo() == ""
	})
	if e.store.state("r2") != "running" {
		t.Fatal("a run on another workspace must not be touched")
	}
}

func TestAFailedWorkspaceBindingClearIsRetried(t *testing.T) {
	e := newCloseEnv(t)
	e.store.set(func() {
		e.store.binding = "ws-9"
		e.store.clearErr = errors.New("database is locked")
	})
	e.closeWorkspace("ws-9")
	eventually(t, "the failed binding clear to be attempted", func() bool {
		_, _, clears := e.store.counts()
		return clears >= 1
	})
	if e.store.boundTo() != "ws-9" || e.projects.count() != 0 {
		t.Fatal("a failed binding clear must leave the binding and announce nothing")
	}
	e.store.set(func() { e.store.clearErr = nil })
	eventually(t, "the binding clear to land", func() bool { return e.store.boundTo() == "" })
	eventually(t, "the project change to be announced", func() bool { return e.projects.count() == 1 })
}

func TestAChildPaneCloseReconcilesItsHostAfterTheDelay(t *testing.T) {
	e := newCloseEnv(t)
	e.store.addRun("r1", "b1", "p1", "ws-1")
	e.store.set(func() { e.store.child["b1"] = true })
	e.closePane("p1")
	eventually(t, "the host to be reconciled", func() bool {
		hosts := e.recon.reconciled()
		return len(hosts) == 1 && hosts[0] == LocalHost
	})
}

func TestACloseRetryStopsWhenItsContextEnds(t *testing.T) {
	e := newCloseEnv(t)
	e.store.addRun("r1", "b1", "p1", "ws-1")
	e.h.delays = []time.Duration{time.Hour}
	e.store.set(func() { e.store.lookupErr = errors.New("runs unreadable") })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.h.ClosePane(ctx, LocalHost, "s", "p1")
	eventually(t, "the failed lookup to be attempted", func() bool {
		lookups, _, _ := e.store.counts()
		return lookups >= 1
	})
	cancel()
	joined := make(chan struct{})
	go func() {
		e.bg.Wait()
		close(joined)
	}()
	select {
	case <-joined:
	case <-time.After(10 * time.Second):
		t.Fatal("a cancelled close retry must end and be joinable")
	}
}

func TestNewCloseHandlerFailsClosedWithoutItsRequiredDependencies(t *testing.T) {
	if _, err := NewCloseHandler(CloseDeps{Store: newFakeCloseStore(), Sessions: &fakeSessions{}, Tasks: appstate.NewBackground()}); err == nil {
		t.Fatal("a close handler without a registry must not be built")
	}
	if _, err := NewCloseHandler(CloseDeps{Registry: NewRegistry(), Sessions: &fakeSessions{}, Tasks: appstate.NewBackground()}); err == nil {
		t.Fatal("a close handler without a store must not be built")
	}
}
