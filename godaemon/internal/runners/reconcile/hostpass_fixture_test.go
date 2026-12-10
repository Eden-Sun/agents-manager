package reconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type hPane struct {
	id, ws, tab string
}

type passHerdr struct {
	mu        sync.Mutex
	n         int
	panes     []hPane
	agents    []ports.HerdrAgentInfo
	procs     map[string][]ports.HerdrProcessInfo
	screens   map[string]string
	errs      map[string][]error
	calls     []string
	emptyWS   bool
	noPanes   bool
	beforeGet func()
	stale     map[string]ports.HerdrAgentInfo
	renames   [][2]string
}

func newPassHerdr() *passHerdr {
	return &passHerdr{procs: map[string][]ports.HerdrProcessInfo{}, screens: map[string]string{}, errs: map[string][]error{}}
}

func (h *passHerdr) fail(method string, err error) {
	h.mu.Lock()
	h.errs[method] = append(h.errs[method], err)
	h.mu.Unlock()
}

func (h *passHerdr) popLocked(method string) error {
	h.calls = append(h.calls, method)
	if q := h.errs[method]; len(q) > 0 {
		h.errs[method] = q[1:]
		return q[0]
	}
	return nil
}

func (h *passHerdr) workspace() (string, hPane) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	ws := fmt.Sprintf("w%d", h.n)
	p := hPane{id: ws + ":p1", ws: ws, tab: ws + ":t1"}
	h.panes = append(h.panes, p)
	return ws, p
}

func (h *passHerdr) tab(ws string) hPane {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	p := hPane{id: fmt.Sprintf("%s:p%d", ws, h.n), ws: ws, tab: fmt.Sprintf("%s:t%d", ws, h.n)}
	h.panes = append(h.panes, p)
	return p
}

func (h *passHerdr) closePane(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, p := range h.panes {
		if p.id == id {
			h.panes = append(h.panes[:i], h.panes[i+1:]...)
			return
		}
	}
}

func (h *passHerdr) hasPane(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.panes {
		if p.id == id {
			return true
		}
	}
	return false
}

func (h *passHerdr) firstRename() ([2]string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.renames) == 0 {
		return [2]string{}, false
	}
	return h.renames[0], true
}

func (h *passHerdr) setAgents(a ...ports.HerdrAgentInfo) {
	h.mu.Lock()
	h.agents = append([]ports.HerdrAgentInfo(nil), a...)
	h.mu.Unlock()
}

func (h *passHerdr) called(method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if c == method {
			n++
		}
	}
	return n
}

func agent(name string, p hPane, status string) ports.HerdrAgentInfo {
	return ports.HerdrAgentInfo{Name: name, Kind: "claude", PaneID: p.id, WorkspaceID: p.ws, TabID: p.tab, Status: status}
}

func withSession(a ports.HerdrAgentInfo, v string) ports.HerdrAgentInfo {
	k := "id"
	a.AgentSession = &ports.HerdrAgentSession{Kind: &k, Value: v}
	return a
}

func (h *passHerdr) SessionSnapshot(context.Context, ports.HostFence, ports.SessionID) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.popLocked("session.snapshot"); err != nil {
		return nil, err
	}
	agentPane := map[string]bool{}
	for _, a := range h.agents {
		agentPane[a.PaneID] = true
	}
	var panes, wss []map[string]any
	seen := map[string]bool{}
	for _, p := range h.panes {
		m := map[string]any{"pane_id": p.id, "workspace_id": p.ws, "tab_id": p.tab, "agent": nil}
		if agentPane[p.id] {
			m["agent"] = "claude"
		}
		panes = append(panes, m)
		if !seen[p.ws] {
			seen[p.ws] = true
			wss = append(wss, map[string]any{"workspace_id": p.ws})
		}
	}
	top := map[string]any{"panes": panes, "workspaces": wss}
	if h.emptyWS {
		top["workspaces"] = []any{}
	}
	if h.noPanes {
		delete(top, "panes")
	}
	return json.Marshal(top)
}

func (h *passHerdr) AgentList(context.Context, ports.HostFence, ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.popLocked("agent.list"); err != nil {
		return nil, err
	}
	return append([]ports.HerdrAgentInfo(nil), h.agents...), nil
}

func (h *passHerdr) AgentGet(_ context.Context, _ ports.HostFence, _ ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	hook := h.beforeGet
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.popLocked("agent.get"); err != nil {
		return nil, err
	}
	if a, ok := h.stale[target]; ok {
		return &a, nil
	}
	for _, a := range h.agents {
		if a.PaneID == target {
			cp := a
			return &cp, nil
		}
	}
	return nil, nil
}

func (h *passHerdr) AgentRename(_ context.Context, _ ports.HostFence, _ ports.SessionID, target, name string) (ports.HerdrAgentInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.popLocked("agent.rename"); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	h.renames = append(h.renames, [2]string{target, name})
	for i := range h.agents {
		if h.agents[i].PaneID == target {
			h.agents[i].Name = name
			return h.agents[i], nil
		}
	}
	return ports.HerdrAgentInfo{}, fmt.Errorf("agent_not_found")
}

func (h *passHerdr) PaneGet(_ context.Context, _ ports.HostFence, _ ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.popLocked("pane.get"); err != nil {
		return nil, err
	}
	for _, p := range h.panes {
		if p.id == paneID {
			return &ports.HerdrPaneInfo{ID: p.id, WorkspaceID: p.ws, TabID: p.tab}, nil
		}
	}
	return nil, nil
}

func (h *passHerdr) PaneProcessInfo(_ context.Context, _ ports.HostFence, _ ports.SessionID, paneID string) ([]ports.HerdrProcessInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.popLocked("pane.process_info"); err != nil {
		return nil, err
	}
	return append([]ports.HerdrProcessInfo(nil), h.procs[paneID]...), nil
}

func (h *passHerdr) PaneRead(_ context.Context, _ ports.HostFence, _ ports.SessionID, paneID string, _ ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.popLocked("pane.read"); err != nil {
		return ports.HerdrPaneRead{}, err
	}
	return ports.HerdrPaneRead{Text: h.screens[paneID]}, nil
}

func (h *passHerdr) PaneClose(_ context.Context, _ ports.HostFence, _ ports.SessionID, paneID string) error {
	h.mu.Lock()
	err := h.popLocked("pane.close")
	h.mu.Unlock()
	if err == nil {
		h.closePane(paneID)
	}
	return err
}

func (h *passHerdr) TabList(_ context.Context, _ ports.HostFence, _ ports.SessionID, ws string) ([]ports.HerdrTabInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.popLocked("tab.list"); err != nil {
		return nil, err
	}
	count := map[string]uint32{}
	for _, p := range h.panes {
		if p.ws == ws {
			count[p.tab]++
		}
	}
	var out []ports.HerdrTabInfo
	for tab, n := range count {
		out = append(out, ports.HerdrTabInfo{ID: tab, WorkspaceID: ws, PaneCount: n})
	}
	return out, nil
}

func (h *passHerdr) TabClose(context.Context, ports.HostFence, ports.SessionID, string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return true, h.popLocked("tab.close")
}

type passHostsFake struct {
	isolated bool
	unknown  bool
}

func (p passHostsFake) SessionForHost(_ context.Context, host string) (string, bool) {
	return "test", !p.unknown && host == "local"
}

func (p passHostsFake) Fence(_ context.Context, host, _ string) (ports.HostFence, bool) {
	return ports.HostFence{HostID: host, Generation: 1}, true
}

func (p passHostsFake) Isolated() bool { return p.isolated }

type noCover struct{}

func (noCover) CoversAgent(ports.HerdrAgentInfo) bool { return false }

type hintsFake struct {
	mu       sync.Mutex
	hints    map[string]string
	err      error
	consumed []string
}

func (f *hintsFake) claim(bot, pane string) {
	f.mu.Lock()
	f.hints[pane] = bot
	f.mu.Unlock()
}

func (f *hintsFake) PruneStale(context.Context)                                {}
func (f *hintsFake) PruneDeadClaims(context.Context, string, string, []string) {}
func (f *hintsFake) ForHost(context.Context, string, string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]string{}
	for k, v := range f.hints {
		out[k] = v
	}
	return out, nil
}

func (f *hintsFake) Consume(_ context.Context, _, pane string) {
	f.mu.Lock()
	delete(f.hints, pane)
	f.consumed = append(f.consumed, pane)
	f.mu.Unlock()
}

type runsFake struct {
	e         *env
	mu        sync.Mutex
	report    observed.Report
	restart   bool
	notRecord bool
	swept     int
	preempt   func(runID string)
}

func (r *runsFake) HasOpenRestartForRun(context.Context, string, string, string) (bool, error) {
	return r.restart, nil
}

func (r *runsFake) ClaudeWorkingReport(context.Context, db.Run) observed.Report { return r.report }

func (r *runsFake) MarkRunExited(_ context.Context, runID, reason string) queue.RunExit {
	if r.notRecord {
		return queue.ExitNotRecorded
	}
	if r.preempt != nil {
		r.preempt(runID)
	}
	if r.e.scalar("SELECT COUNT(*) FROM runs WHERE id=? AND state IN ('starting','running','stopping')", runID) == int64(0) {
		return queue.ExitAlreadyEnded
	}
	r.e.exec("UPDATE runs SET state='exited', exit_reason=?, ended_at=? WHERE id=? AND state IN ('starting','running','stopping')", reason, db.Now(), runID)
	return queue.ExitRecorded
}

func (r *runsFake) SweepStuckTurns(context.Context, string) {
	r.mu.Lock()
	r.swept++
	r.mu.Unlock()
}

type retireFake struct {
	e           *env
	mu          sync.Mutex
	why         map[string]string
	refuse      map[string]bool
	block       map[string]string
	blockErr    error
	maintenance bool
	maintErr    error
}

func (r *retireFake) RetireChild(_ context.Context, botID, why string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refuse[botID] {
		return false, nil
	}
	r.why[botID] = why
	r.e.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), botID)
	return false, nil
}

func (r *retireFake) RetirementBlock(_ context.Context, botID string) (*string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.blockErr != nil {
		return nil, r.blockErr
	}
	if b, ok := r.block[botID]; ok {
		return &b, nil
	}
	return nil, nil
}

func (r *retireFake) HerdrMaintenanceActive(context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maintenance, r.maintErr
}

type watchFake struct {
	mu        sync.Mutex
	watched   []string
	unwatched []string
	captures  []string
	notices   []string
}

func (w *watchFake) WatchPane(_ context.Context, _, _, pane string) {
	w.mu.Lock()
	w.watched = append(w.watched, pane)
	w.mu.Unlock()
}

func (w *watchFake) UnwatchPane(_ context.Context, _, _, pane string) {
	w.mu.Lock()
	w.unwatched = append(w.unwatched, pane)
	w.mu.Unlock()
}

func (w *watchFake) ScheduleCodexNoticeCapture(_, runID string) {
	w.mu.Lock()
	w.notices = append(w.notices, runID)
	w.mu.Unlock()
}

func (w *watchFake) SpawnAdoptedCapture(runID, _ string) {
	w.mu.Lock()
	w.captures = append(w.captures, runID)
	w.mu.Unlock()
}

type surveyFake struct {
	mu       sync.Mutex
	scanned  int
	complete bool
	gc       int
	notified int
	shared   SharedOwned
	cover    AgentCover
}

func (s *surveyFake) SpawnDetectGithubHost(string) {}
func (s *surveyFake) HandoffFootprint(context.Context, string, string) (AgentCover, error) {
	if s.cover != nil {
		return s.cover, nil
	}
	return noCover{}, nil
}

func (s *surveyFake) Shared(context.Context, string) (SharedOwned, bool, error) {
	return s.shared, s.shared != nil, nil
}

func (s *surveyFake) ScanPanesSnapshot(context.Context, string, json.RawMessage) (bool, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scanned++
	return s.complete, 0, nil
}

func (s *surveyFake) GCPanes(context.Context, string) (int, error) {
	s.mu.Lock()
	s.gc++
	s.mu.Unlock()
	return 0, nil
}

func (s *surveyFake) NotifyUnownedAndOrphans(context.Context, string) error {
	s.mu.Lock()
	s.notified++
	s.mu.Unlock()
	return nil
}

type modelsFake struct {
	mu        sync.Mutex
	corrected []string
	synced    []string
	probeDue  bool
	pids      []int64
	resets    []string
	effort    string
	messages  []string
}

func (m *modelsFake) CorrectRuntimeFromScreen(_ context.Context, runID, _ string) bool {
	m.mu.Lock()
	m.corrected = append(m.corrected, runID)
	m.mu.Unlock()
	return true
}

func (m *modelsFake) SyncChildIdentity(_ context.Context, _ string, bot db.Bot, _ string, pid *int64) {
	m.mu.Lock()
	m.synced = append(m.synced, bot.ID)
	if pid != nil {
		m.pids = append(m.pids, *pid)
	}
	m.mu.Unlock()
}

func (m *modelsFake) ProbeDue(string, string, string) bool { return m.probeDue }
func (m *modelsFake) ResetProbe(_, botID, _ string) {
	m.mu.Lock()
	m.resets = append(m.resets, botID)
	m.mu.Unlock()
}

func (m *modelsFake) ClaudeDefaultEffort(context.Context, string, *string, string) (string, error) {
	if m.effort == "" {
		return "", errInjected
	}
	return m.effort, nil
}

func (m *modelsFake) InsertSystemMessage(_ context.Context, conv, msg string) error {
	m.mu.Lock()
	m.messages = append(m.messages, conv+"|"+msg)
	m.mu.Unlock()
	return nil
}

type statusFake struct {
	mu  sync.Mutex
	ids []string
}

func (s *statusFake) EmitBotStatus(_ context.Context, id string) {
	s.mu.Lock()
	s.ids = append(s.ids, id)
	s.mu.Unlock()
}

type deferFake struct {
	mu sync.Mutex
	n  int
}

func (d *deferFake) ScheduleDeferredPass(string) {
	d.mu.Lock()
	d.n++
	d.mu.Unlock()
}

func (d *deferFake) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.n
}

type passEnv struct {
	*env
	pass   *HostPass
	herdr  *passHerdr
	hosts  passHostsFake
	hints  *hintsFake
	runs   *runsFake
	retire *retireFake
	watch  *watchFake
	survey *surveyFake
	models *modelsFake
	status *statusFake
	defers *deferFake
	events *recorder
	locks  *appstate.BotLocks
}

func newPassEnv(t *testing.T) *passEnv {
	t.Helper()
	e := newEnv(t)
	pe := &passEnv{env: e, herdr: newPassHerdr(), hints: &hintsFake{hints: map[string]string{}}, runs: &runsFake{e: e},
		retire: &retireFake{e: e, why: map[string]string{}, refuse: map[string]bool{}, block: map[string]string{}},
		watch:  &watchFake{}, survey: &surveyFake{complete: true}, models: &modelsFake{}, status: &statusFake{}, defers: &deferFake{},
		events: newRecorder(), locks: appstate.NewBotLocks()}
	pe.rebuild()
	return pe
}

func (pe *passEnv) rebuild() {
	pass, err := NewHostPass(HostPassDeps{Store: pe.store, Herdr: pe.herdr, Hosts: pe.hosts, Hints: pe.hints, Runs: pe.runs, Retire: pe.retire,
		Watch: pe.watch, Survey: pe.survey, Models: pe.models, Locks: pe.locks, Events: pe.events, Status: pe.status, Deferred: pe.defers})
	if err != nil {
		pe.t.Fatal(err)
	}
	pe.pass = pass
}

func (pe *passEnv) reconcile() error {
	_, err := pe.pass.ReconcileLocked(context.Background(), "local")
	return err
}

func (pe *passEnv) mustReconcile() []Lost {
	pe.t.Helper()
	lost, err := pe.pass.ReconcileLocked(context.Background(), "local")
	if err != nil {
		pe.t.Fatal(err)
	}
	return lost
}

func (pe *passEnv) insertRun(bot, state string, p *hPane, agentName string) string {
	pe.t.Helper()
	id := db.NewULID()
	var pane, ws, tab any
	if p != nil {
		pane, ws, tab = p.id, p.ws, p.tab
	}
	var name any
	if agentName != "" {
		name = agentName
	}
	pe.exec("INSERT INTO runs (id,bot_id,state,agent_status,workspace_id,pane_id,tab_id,agent_name,herdr_session,started_at) VALUES (?,?,?,'idle',?,?,?,?,'test',?)",
		id, bot, state, ws, pane, tab, name, db.Now())
	time.Sleep(2 * time.Millisecond)
	return id
}

func (pe *passEnv) child(parent, name, agentName string, p hPane) (string, string) {
	pe.t.Helper()
	id := pe.bot(name, "claude", "p-local")
	pe.exec("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?", parent, id)
	return id, pe.insertRun(id, "running", &p, agentName)
}

func (pe *passEnv) runOf(bot string) *db.Run {
	pe.t.Helper()
	var run *db.Run
	id := pe.strings("SELECT id FROM runs WHERE bot_id=? ORDER BY rowid DESC LIMIT 1", bot)
	if len(id) == 0 {
		return nil
	}
	if err := pe.store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.Fetch[db.Run](context.Background(), q, id[0])
		return err
	}); err != nil {
		pe.t.Fatal(err)
	}
	return run
}

func (pe *passEnv) botRow(id string) *db.Bot {
	pe.t.Helper()
	var bot *db.Bot
	if err := pe.store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](context.Background(), q, id)
		return err
	}); err != nil {
		pe.t.Fatal(err)
	}
	return bot
}

func (pe *passEnv) children() []db.Bot {
	pe.t.Helper()
	var out []db.Bot
	for _, id := range pe.strings("SELECT id FROM bots WHERE managed_by='child' AND deleted_at IS NULL ORDER BY created_at, rowid") {
		out = append(out, *pe.botRow(id))
	}
	return out
}

func (pe *passEnv) n64(stmt string, args ...any) int64 {
	pe.t.Helper()
	v, ok := pe.scalar(stmt, args...).(int64)
	if !ok {
		pe.t.Fatalf("not an integer: %s", stmt)
	}
	return v
}

func opt(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}
