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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeStatusStore struct {
	mu          sync.Mutex
	runs        map[string]*db.Run
	paneRun     map[string]string
	handedOff   map[string]string
	inFlight    map[string]bool
	lookupErr   error
	writeErr    error
	handoffErr  error
	writesTried int
	kind        string
}

func newFakeStatusStore() *fakeStatusStore {
	return &fakeStatusStore{runs: map[string]*db.Run{}, paneRun: map[string]string{}, handedOff: map[string]string{}, inFlight: map[string]bool{}}
}

func (f *fakeStatusStore) addRun(id, bot, pane, state, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[id] = &db.Run{ID: id, BotID: bot, State: state, AgentStatus: status}
	f.paneRun[pane] = id
}

func (f *fakeStatusStore) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeStatusStore) status(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[id].AgentStatus
}

func (f *fakeStatusStore) ActiveRunsForPane(_ context.Context, _, pane, _, _ string) ([]db.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lookupErr != nil {
		return nil, f.lookupErr
	}
	id, ok := f.paneRun[pane]
	if !ok {
		return nil, nil
	}
	r := f.runs[id]
	if r.State == "exited" {
		return nil, nil
	}
	return []db.Run{*r}, nil
}

func (f *fakeStatusStore) BotHandedOffTo(_ context.Context, bot string) (*string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.handoffErr != nil {
		return nil, f.handoffErr
	}
	if to, ok := f.handedOff[bot]; ok {
		return &to, nil
	}
	return nil, nil
}

func (f *fakeStatusStore) SetAgentStatus(_ context.Context, runID, status string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writesTried++
	if f.writeErr != nil {
		return f.writeErr
	}
	f.runs[runID].AgentStatus = status
	return nil
}

func (f *fakeStatusStore) InFlightTurn(_ context.Context, runID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inFlight[runID], nil
}

func (f *fakeStatusStore) RunByID(_ context.Context, runID string) (*db.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[runID]
	if !ok {
		return nil, nil
	}
	c := *r
	return &c, nil
}

func (f *fakeStatusStore) BotKind(_ context.Context, bot string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kind == "" {
		return "claude", nil
	}
	return f.kind, nil
}

type statusEnv struct {
	t      *testing.T
	store  *fakeStatusStore
	client *fakeClient
	reg    *Registry
	sp     *StatusPath
	bg     *appstate.Background
	key    PaneKey
}

func newStatusEnv(t *testing.T, pane string) *statusEnv {
	t.Helper()
	store := newFakeStatusStore()
	client := newFakeClient()
	client.setPane("working")
	reg := NewRegistry()
	bg := appstate.NewBackground()
	t.Cleanup(bg.Stop)
	sp, err := NewStatusPath(StatusDeps{
		Registry:    reg,
		Store:       store,
		Sessions:    &fakeSessions{client: client, hasClient: true, session: "s"},
		Tasks:       bg,
		Receipt:     &fakeReceipt{},
		DangerousRm: fakeDangerousRm{},
	})
	if err != nil {
		t.Fatal(err)
	}
	sp.replays = []time.Duration{time.Millisecond, 2 * time.Millisecond}
	return &statusEnv{t: t, store: store, client: client, reg: reg, sp: sp, bg: bg, key: PaneKey{Host: LocalHost, Session: "s", Pane: pane}}
}

type fakeReceipt struct {
	report observed.Report
	err    error
}

func (f *fakeReceipt) ClaudeWorkingReport(context.Context, db.Run) (observed.Report, error) {
	return f.report, f.err
}

type fakeDangerousRm struct{}

func (fakeDangerousRm) OnHerdrStatus(string) {}

func statusEvent(pane, status string) herdr.Event {
	raw, _ := json.Marshal(map[string]any{"pane_id": pane, "agent": "claude", "agent_status": status})
	return herdr.Event{Event: "pane.agent_status_changed", Data: raw}
}

func agentStatusEvent2(pane, agent, status string) herdr.Event {
	raw, _ := json.Marshal(map[string]any{"pane_id": pane, "agent": agent, "agent_status": status})
	return herdr.Event{Event: "pane_agent_status_changed", Data: raw}
}

func (e *statusEnv) handle(ev herdr.Event) {
	e.sp.Status(context.Background(), LocalHost, "s", ev)
}

func (e *statusEnv) pending() bool {
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	_, ok := e.sp.repairs[e.key]
	return ok
}

func (e *statusEnv) failWrites(err error) {
	e.store.set(func() { e.store.writeErr = err })
}

func (e *statusEnv) healWrites() {
	e.store.set(func() { e.store.writeErr = nil })
}

func (e *statusEnv) waitRepairsAtLeast(n int) {
	e.t.Helper()
	eventually(e.t, "replays to exhaust", func() bool {
		e.sp.mu.Lock()
		defer e.sp.mu.Unlock()
		return len(e.sp.repairs) >= n
	})
}

func TestAStaleReplayThatGetsThePaneAfterANewerEventWritesNothing(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.reg.SetStatusSeq(e.key, 5)
	stale := uint64(0)
	e.sp.try(context.Background(), LocalHost, "s", statusEvent("p1", "idle"), 1, &stale)
	if e.store.status("r1") != "working" || e.store.writesTried != 0 {
		t.Fatalf("a stale replay wrote %q (%d writes)", e.store.status("r1"), e.store.writesTried)
	}
}

func TestACodexUnknownIsKeptWhileStartingAndFoldedWhenRunning(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "starting", "unknown")
	e.handle(agentStatusEvent2("p1", "codex", "unknown"))
	if got := e.store.status("r1"); got != "unknown" {
		t.Fatalf("starting codex: status = %q; want unknown", got)
	}
	e.store.set(func() { e.store.runs["r1"].State = "running"; e.store.runs["r1"].AgentStatus = "working" })
	e.handle(agentStatusEvent2("p1", "codex", "unknown"))
	if got := e.store.status("r1"); got != "idle" {
		t.Fatalf("running codex: status = %q; want idle", got)
	}
}

func TestAStatusValueHerdrAddsLaterIsStoredAsUnknownNotDropped(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.handle(statusEvent("p1", "waiting"))
	if got := e.store.status("r1"); got != "unknown" {
		t.Fatalf("status = %q; want unknown", got)
	}
}

func TestAStatusWriteThatFailsIsReplayedUntilItLands(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.failWrites(errors.New("database is locked"))
	e.handle(statusEvent("p1", "idle"))
	if got := e.store.status("r1"); got != "working" {
		t.Fatalf("failed write changed the row to %q", got)
	}
	e.healWrites()
	eventually(t, "the failed status to land", func() bool { return e.store.status("r1") == "idle" })
}

func TestAStatusWriteThatOutlastsTheReplayIsRepairedWithoutANewEvent(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.client.setPane("idle")
	e.failWrites(errors.New("database is locked"))
	e.handle(statusEvent("p1", "idle"))
	e.waitRepairsAtLeast(1)
	if e.sp.RepairPending(context.Background()) != 1 || !e.pending() {
		t.Fatal("a pane whose write keeps failing must stay in the repair list")
	}
	e.healWrites()
	if left := e.sp.RepairPending(context.Background()); left != 0 {
		t.Fatalf("repair left %d panes", left)
	}
	if got := e.store.status("r1"); got != "idle" {
		t.Fatalf("status = %q; want idle from the repair re-read", got)
	}
}

func TestARepairWritesWhatHerdrSaysNowNotTheStaleEvent(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.client.setPane("working")
	e.failWrites(errors.New("database is locked"))
	e.handle(statusEvent("p1", "idle"))
	e.waitRepairsAtLeast(1)
	e.healWrites()
	e.sp.RepairPending(context.Background())
	if got := e.store.status("r1"); got != "working" {
		t.Fatalf("status = %q; the stale idle must not be written back", got)
	}
}

func TestAPendingRepairIsDroppedOnceItsRunIsGone(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.failWrites(errors.New("database is locked"))
	e.handle(statusEvent("p1", "idle"))
	e.waitRepairsAtLeast(1)
	e.set(func() { e.store.runs["r1"].State = "exited" })
	e.healWrites()
	if left := e.sp.RepairPending(context.Background()); left != 0 {
		t.Fatalf("repair kept %d panes for an exited run", left)
	}
	if got := e.store.status("r1"); got != "working" {
		t.Fatalf("an exited run was written: %q", got)
	}
}

func (e *statusEnv) set(fn func()) { e.store.set(fn) }

func TestAStatusRepairFollowsThePaneToItsReplacementRun(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.failWrites(errors.New("database is locked"))
	e.sp.try(context.Background(), LocalHost, "s", statusEvent("p1", "idle"), 2, nil)
	if got := e.repairRun(); got != "r1" {
		t.Fatalf("registration run = %q; want r1", got)
	}
	e.set(func() { e.store.runs["r1"].State = "exited" })
	e.store.addRun("r2", "b1", "p1", "running", "idle")
	e.sp.try(context.Background(), LocalHost, "s", statusEvent("p1", "working"), 2, nil)
	if got := e.repairRun(); got != "r2" {
		t.Fatalf("registration run = %q; want it to follow to r2", got)
	}
	e.healWrites()
	e.sp.RepairPending(context.Background())
	if e.pending() {
		t.Fatal("repair must finish once the database recovers")
	}
}

func (e *statusEnv) repairRun() string {
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	if r := e.sp.repairs[e.key]; r.runID != nil {
		return *r.runID
	}
	return ""
}

func TestARepairSweepNeverErasesANewerRegistrationForItsPane(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.failWrites(errors.New("database is locked"))
	e.sp.try(context.Background(), LocalHost, "s", statusEvent("p1", "idle"), 2, nil)
	e.set(func() { e.store.runs["r1"].State = "exited" })
	e.store.addRun("r2", "b1", "p1", "running", "idle")
	e.sp.afterRun = func(key PaneKey) {
		e.sp.markRepair(key, ptr("r2"))
	}
	e.sp.RepairPending(context.Background())
	if got := e.repairRun(); got != "r2" {
		t.Fatalf("registration run = %q; the sweep erased the newer registration", got)
	}
}

func ptr(s string) *string { return &s }

func TestAStatusEventWhoseRunLookupOutlastsTheReplayIsRepairedWithoutANewEvent(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.client.setPane("idle")
	e.set(func() { e.store.lookupErr = errors.New("runs unreadable") })
	e.handle(statusEvent("p1", "idle"))
	if !e.pending() {
		t.Fatal("a failed run lookup must register the pane")
	}
	e.set(func() { e.store.lookupErr = nil })
	e.sp.RepairPending(context.Background())
	if e.pending() {
		t.Fatal("repair must complete after the lookup recovers")
	}
	if got := e.store.status("r1"); got != "idle" {
		t.Fatalf("status = %q; want idle from the re-read", got)
	}
}

func TestARepairRegistrationIsDroppedOnceTheProjectIsHandedOff(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.sp.markRepair(e.key, nil)
	e.set(func() { e.store.handedOff["b1"] = "mac" })
	e.handle(statusEvent("p1", "idle"))
	if e.pending() {
		t.Fatal("a handed-off project must not leave a repair behind")
	}
	if got := e.store.status("r1"); got != "working" {
		t.Fatalf("handed-off status written: %q", got)
	}
}

func TestTheRepairLoopNeverReadsAHandedOffPane(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.sp.markRepair(e.key, nil)
	e.set(func() { e.store.handedOff["b1"] = "mac" })
	reads := e.client.paneReads()
	if left := e.sp.RepairPending(context.Background()); left != 0 {
		t.Fatalf("pending = %d; want 0", left)
	}
	if e.client.paneReads() != reads {
		t.Fatal("the repair loop must not read a handed-off pane")
	}
}

func TestAStatusEventForAPaneWithNoRunDropsItsRegistration(t *testing.T) {
	e := newStatusEnv(t, "pane-no-run")
	e.sp.markRepair(e.key, nil)
	e.handle(statusEvent("pane-no-run", "idle"))
	if e.pending() {
		t.Fatal("a pane with no run has nothing to repair")
	}
}

func TestAClaudeWorkingReportThatFailsIsRepairedNotWrittenAsWorking(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "idle")
	e.sp.d.Receipt = &fakeReceipt{err: errors.New("database is locked")}
	e.handle(statusEvent("p1", "working"))
	if got := e.store.status("r1"); got != "idle" || e.store.writesTried != 0 {
		t.Fatalf("a failed receipt read wrote %q (%d writes); want no write", got, e.store.writesTried)
	}
	if !e.pending() {
		t.Fatal("a failed receipt read must register the pane for repair")
	}
}

func TestAClaudeWorkingReportWithoutAReceiptSourceIsRepairedNotWrittenAsWorking(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "idle")
	e.sp.d.Receipt = nil
	e.handle(statusEvent("p1", "working"))
	if got := e.store.status("r1"); got != "idle" || e.store.writesTried != 0 {
		t.Fatalf("a missing receipt source wrote %q (%d writes); want no write", got, e.store.writesTried)
	}
	if !e.pending() {
		t.Fatal("a missing receipt source must register the pane for repair")
	}
}

func TestAStatusEventWithoutTheDangerousRmGuardIsRepairedNotWritten(t *testing.T) {
	e := newStatusEnv(t, "p1")
	e.store.addRun("r1", "b1", "p1", "running", "working")
	e.sp.d.DangerousRm = nil
	e.handle(statusEvent("p1", "idle"))
	if got := e.store.status("r1"); got != "working" || e.store.writesTried != 0 {
		t.Fatalf("a missing dangerous-rm guard wrote %q (%d writes); want no write", got, e.store.writesTried)
	}
	if !e.pending() {
		t.Fatal("a missing dangerous-rm guard must register the pane for repair")
	}
}

func TestStatusPathFailsClosedWithoutItsRequiredDependencies(t *testing.T) {
	if _, err := NewStatusPath(StatusDeps{Store: newFakeStatusStore(), Sessions: &fakeSessions{}, Tasks: appstate.NewBackground()}); err == nil {
		t.Fatal("a status path without a registry must not be built")
	}
	if _, err := NewStatusPath(StatusDeps{Registry: NewRegistry(), Sessions: &fakeSessions{}, Tasks: appstate.NewBackground()}); err == nil {
		t.Fatal("a status path without a store must not be built")
	}
}

var _ ports.BgTasks = (*appstate.Background)(nil)
