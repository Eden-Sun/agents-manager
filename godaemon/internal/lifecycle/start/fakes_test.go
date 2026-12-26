package start

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type herdrCall struct {
	method string
	params map[string]any
}

type fakeTab struct {
	id    string
	ws    string
	panes []string
}

type fakeAgent struct {
	name, pane, ws, tab, kind, terminal, session string
}

type fakeHerdr struct {
	mu         sync.Mutex
	seq        int
	calls      []herdrCall
	tabs       []*fakeTab
	agents     []*fakeAgent
	failNext   map[string]error
	alwaysFail map[string]error
	onWait     func()
	onCall     func(method string)
	stubborn   bool
}

func newFakeHerdr() *fakeHerdr { return &fakeHerdr{failNext: map[string]error{}} }

func (h *fakeHerdr) id(prefix string) string {
	h.seq++
	return fmt.Sprintf("%s-%d", prefix, h.seq)
}

func (h *fakeHerdr) record(method string, params map[string]any) error {
	h.calls = append(h.calls, herdrCall{method, params})
	if h.onCall != nil {
		h.onCall(method)
	}
	if err, ok := h.failNext[method]; ok {
		delete(h.failNext, method)
		return err
	}
	return h.alwaysFail[method]
}

func (h *fakeHerdr) newTab(ws string) herdr.PaneInfo {
	t := &fakeTab{id: h.id("tab"), ws: ws, panes: []string{h.id("pane")}}
	h.tabs = append(h.tabs, t)
	return herdr.PaneInfo{PaneID: t.panes[0], WorkspaceID: ws, TabID: t.id}
}

func (h *fakeHerdr) WorkspaceGet(id string) (*herdr.WorkspaceInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("workspace.get", map[string]any{"workspace_id": id}); err != nil {
		return nil, err
	}
	for _, t := range h.tabs {
		if t.ws == id {
			return &herdr.WorkspaceInfo{WorkspaceID: id}, nil
		}
	}
	return nil, nil
}

func (h *fakeHerdr) WorkspaceCreate(cwd, label string, env any) (herdr.WorkspaceInfo, herdr.PaneInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("workspace.create", map[string]any{"cwd": cwd, "label": label}); err != nil {
		return herdr.WorkspaceInfo{}, herdr.PaneInfo{}, err
	}
	ws := h.id("ws")
	return herdr.WorkspaceInfo{WorkspaceID: ws}, h.newTab(ws), nil
}

func (h *fakeHerdr) WorkspaceClose(ws string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("workspace.close", map[string]any{"workspace_id": ws}); err != nil {
		return err
	}
	kept := h.tabs[:0]
	for _, t := range h.tabs {
		if t.ws != ws {
			kept = append(kept, t)
		}
	}
	h.tabs = kept
	return nil
}

func (h *fakeHerdr) TabCreate(ws, cwd, label string, env any) (herdr.PaneInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("tab.create", map[string]any{"workspace_id": ws, "cwd": cwd, "label": label}); err != nil {
		return herdr.PaneInfo{}, err
	}
	return h.newTab(ws), nil
}

func (h *fakeHerdr) TabList(ws string) ([]herdr.TabInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("tab.list", map[string]any{"workspace_id": ws}); err != nil {
		return nil, err
	}
	var out []herdr.TabInfo
	for _, t := range h.tabs {
		if t.ws == ws {
			out = append(out, herdr.TabInfo{TabID: t.id, PaneCount: uint32(len(t.panes))})
		}
	}
	return out, nil
}

func (h *fakeHerdr) TabClose(tab string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("tab.close", map[string]any{"tab_id": tab}); err != nil {
		return false, err
	}
	for i, t := range h.tabs {
		if t.id == tab {
			h.tabs = append(h.tabs[:i], h.tabs[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (h *fakeHerdr) PaneClose(pane string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("pane.close", map[string]any{"pane_id": pane}); err != nil {
		return err
	}
	for _, t := range h.tabs {
		for i, p := range t.panes {
			if p == pane {
				t.panes = append(t.panes[:i], t.panes[i+1:]...)
			}
		}
	}
	return nil
}

func (h *fakeHerdr) PaneSendText(pane, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.record("pane.send_text", map[string]any{"pane_id": pane, "text": text})
}

func (h *fakeHerdr) paneLoc(pane string) (string, string) {
	for _, t := range h.tabs {
		for _, p := range t.panes {
			if p == pane {
				return t.ws, t.id
			}
		}
	}
	return "", ""
}

func (h *fakeHerdr) AgentStart(name, kind, pane string, args []string, timeoutMS uint64) (herdr.AgentInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("agent.start", map[string]any{"name": name, "kind": kind, "pane_id": pane, "args": args}); err != nil {
		return herdr.AgentInfo{}, err
	}
	ws, tab := h.paneLoc(pane)
	a := &fakeAgent{name: name, pane: pane, ws: ws, tab: tab, kind: kind, terminal: "term-" + pane}
	h.agents = append(h.agents, a)
	return h.info(a), nil
}

func (h *fakeHerdr) info(a *fakeAgent) herdr.AgentInfo {
	name, kind, term := a.name, a.kind, a.terminal
	info := herdr.AgentInfo{Name: &name, Agent: &kind, TerminalID: &term, AgentStatus: herdr.StatusIdle, WorkspaceID: a.ws, TabID: a.tab, PaneID: a.pane}
	if a.session != "" {
		info.AgentSession, _ = json.Marshal(map[string]any{"kind": "id", "value": a.session})
	}
	return info
}

func (h *fakeHerdr) AgentGet(target string) (*herdr.AgentInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.record("agent.get", map[string]any{"target": target}); err != nil {
		return nil, err
	}
	for _, a := range h.agents {
		if a.name == target || a.pane == target {
			info := h.info(a)
			return &info, nil
		}
	}
	return nil, nil
}

func (h *fakeHerdr) AgentWaitReady(kind, target string, until []herdr.AgentStatus, timeoutMS uint64) (herdr.AgentInfo, error) {
	h.mu.Lock()
	if err := h.record("agent.wait", map[string]any{"target": target}); err != nil {
		h.mu.Unlock()
		return herdr.AgentInfo{}, err
	}
	var found *fakeAgent
	for _, a := range h.agents {
		if a.pane == target {
			found = a
		}
	}
	hook := h.onWait
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	if found == nil {
		return herdr.AgentInfo{}, fmt.Errorf("no agent on %s", target)
	}
	return h.info(found), nil
}

func (h *fakeHerdr) methods() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, c := range h.calls {
		out = append(out, c.method)
	}
	return out
}

func (h *fakeHerdr) callsTo(method string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, c := range h.calls {
		if c.method == method {
			out = append(out, c.params)
		}
	}
	return out
}

func (h *fakeHerdr) tabsIn(ws string) []fakeTab {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []fakeTab
	for _, t := range h.tabs {
		if t.ws == ws {
			out = append(out, *t)
		}
	}
	return out
}

func (h *fakeHerdr) occupy(name, pane, terminal, kind, session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tabs = append(h.tabs, &fakeTab{id: "tab-" + pane, ws: "ws-old", panes: []string{pane}})
	h.agents = append(h.agents, &fakeAgent{name: name, pane: pane, ws: "ws-old", tab: "tab-" + pane, kind: kind, terminal: terminal, session: session})
}

type startWorld struct {
	beforeInsert  func()
	gate          sync.Locker
	launchedModes []string
	herdr         *fakeHerdr
	identities    map[string]*ports.IdentityInfo
	loggedOut     map[string]bool
	recheck       map[string]*bool
	onboarded     []string
	stdout        string
	flags         StartFlags
	launchErr     error
	pretrusted    []string
	afterStart    func(runID string)
	nudgeArmed    []string
	priorBusy     *string
	detectCalls   int
	detectErr     error
	afterDetect   map[string]*ports.IdentityInfo
}

func (w *world) Fence(_ context.Context, host string) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}
func (w *world) IsCurrent(_ context.Context, f ports.HostFence) (bool, error) {
	return w.rw.hostGen == 0 || f.Generation == w.rw.hostGen, nil
}
func (w *world) Home(context.Context, ports.HostFence) (string, error) { return "/home/u", nil }
func (w *world) TargetEpoch(context.Context, string) *int64            { return nil }
func (w *world) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	return true, fn(ctx)
}
func (w *world) Stdout(context.Context, string, string, time.Duration, string) (string, error) {
	return w.sw.stdout, nil
}
func (w *world) ExecIfCurrent(context.Context, ports.HostFence, string) (string, bool, error) {
	return w.sw.stdout, true, nil
}

func (w *world) SessionForBot(context.Context, db.Bot, string, *ports.HostFence) (ports.SessionID, bool) {
	return "test", true
}
func (w *world) Herdr(context.Context, string, ports.SessionID, *ports.HostFence) (HerdrClient, bool) {
	return w.sw.herdr, true
}
func (w *world) SessionConnected(context.Context, string, ports.SessionID, *ports.HostFence) bool {
	return true
}
func (w *world) WatchPane(context.Context, string, ports.SessionID, string) {}

func (w *world) ForHost(_ context.Context, host, name string) *ports.IdentityInfo {
	return w.sw.identities[host+"/"+name]
}
func (w *world) EnsureHostToolsDetected(context.Context, string) error {
	w.sw.detectCalls++
	if w.sw.detectErr != nil {
		return w.sw.detectErr
	}
	for k, v := range w.sw.afterDetect {
		w.sw.identities[k] = v
	}
	return nil
}
func (w *world) CachedLoggedOut(_ context.Context, host, name string) bool {
	return w.sw.loggedOut[host+"/"+name]
}
func (w *world) RecheckLogin(_ context.Context, host, name string) *bool {
	return w.sw.recheck[host+"/"+name]
}
func (w *world) LocalHome() string { return "/home/u" }
func (w *world) EnsureClaudeOnboarded(dir string) bool {
	w.sw.onboarded = append(w.sw.onboarded, dir)
	return true
}

func (w *world) KindInstalled(context.Context, string, string) error       { return nil }
func (w *world) ClaudeHookWarning(context.Context, db.Bot, string) *string { return nil }
func (w *world) RefuseHandedOff(context.Context, ports.BotID) error        { return w.rw.handedOff }
func (w *world) ExpertHostGate(string) sync.Locker {
	if w.sw.gate != nil {
		return w.sw.gate
	}
	return &sync.Mutex{}
}
func (w *world) LaunchRev(db.Bot) string { return "rev" }
func (w *world) Pretrust(_ context.Context, _ db.Bot, _ string, dir string) []string {
	w.sw.pretrusted = append(w.sw.pretrusted, dir)
	return nil
}

func (w *world) Prepare(_ context.Context, req LaunchRequest) (LaunchPlan, error) {
	if w.sw.launchErr != nil {
		return LaunchPlan{}, w.sw.launchErr
	}
	w.sw.launchedModes = append(w.sw.launchedModes, req.Project.Mode)
	return LaunchPlan{Agent: w.AgentName(req.Project.Label, req.Bot.ID), Env: map[string]any{}, Args: botArgs(req.Bot)}, nil
}

func (w *world) StartFlags(context.Context) (StartFlags, error) { return w.sw.flags, nil }

func (w *world) StageLocal(_ context.Context, _, transcript, _ string) string {
	w.rw.staged = append(w.rw.staged, transcript)
	return ""
}
func (w *world) HasClaudeShape(string) bool           { return true }
func (w *world) RewindAnchor(context.Context, string) {}

func (w *world) PriorRunEndedBusy(context.Context, db.Bot, bool) *string {
	if hook := w.sw.beforeInsert; hook != nil {
		w.sw.beforeInsert = nil
		hook()
	}
	return w.sw.priorBusy
}
func (w *world) BusyBeforeRestart(context.Context, db.Bot, bool) *string { return nil }
func (w *world) Arm(_ context.Context, _ db.Bot, runID, busy string) {
	w.sw.nudgeArmed = append(w.sw.nudgeArmed, runID+":"+busy)
}

func (w *world) AfterStartResumeMenu(_ context.Context, _, runID string, reported herdr.AgentStatus, _ *ports.HostFence) herdr.AgentStatus {
	if w.sw.afterStart != nil {
		w.sw.afterStart(runID)
	}
	return reported
}
func (w *world) ClaudeLiveStartFresh(string) {}
func (w *world) SpawnBootVersionRead(context.Context, HerdrClient, *ports.HostFence, string, string, string, string) {
}
func (w *world) ScheduleCodexNoticeCapture(string, string) {}
func (w *world) ApplyGrokStartupEffort(context.Context, db.Bot, string, string, HerdrClient) error {
	return nil
}
func (w *world) ShimExportLine(dir string) string       { return "export PATH=" + dir + ":$PATH" }
func (w *world) CodexVersionProbe() string              { return "codex --version" }
func (w *world) RememberCodexCLIVersion(string, string) {}
func (w *world) AgyClone(_ context.Context, _ db.Bot, _, from, _, _ string) AgyCopy {
	return AgyCopy{SessionID: from + "-copy"}
}

func (w *world) NativeStart(context.Context, ports.BotID, bool) APIStart {
	return APIStart{Unexpected: true}
}
