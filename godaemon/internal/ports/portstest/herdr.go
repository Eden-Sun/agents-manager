package portstest

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type FakeHostRuntime struct {
	mu          sync.Mutex
	log         *CallLog
	fences      map[ports.HostID]ports.HostFence
	botSessions map[string]ports.SessionID
	runSessions map[ports.RunID]ports.SessionID
	connected   map[string]bool
	err         error
}

func NewFakeHostRuntime(log *CallLog) *FakeHostRuntime {
	return &FakeHostRuntime{
		log:         log,
		fences:      make(map[ports.HostID]ports.HostFence),
		botSessions: make(map[string]ports.SessionID),
		runSessions: make(map[ports.RunID]ports.SessionID),
		connected:   make(map[string]bool),
	}
}

func (h *FakeHostRuntime) PortMode() ports.Mode { return ports.ModeReplay }

func (h *FakeHostRuntime) SetFence(host ports.HostID, fence ports.HostFence) {
	h.mu.Lock()
	if h.fences == nil {
		h.fences = make(map[ports.HostID]ports.HostFence)
	}
	h.fences[host] = fence
	h.mu.Unlock()
}

func (h *FakeHostRuntime) SetBotSession(host ports.HostID, bot ports.BotID, session ports.SessionID) {
	h.mu.Lock()
	if h.botSessions == nil {
		h.botSessions = make(map[string]ports.SessionID)
	}
	h.botSessions[host+"/"+bot] = session
	h.mu.Unlock()
}

func (h *FakeHostRuntime) SetRunSession(run ports.RunID, session ports.SessionID) {
	h.mu.Lock()
	if h.runSessions == nil {
		h.runSessions = make(map[ports.RunID]ports.SessionID)
	}
	h.runSessions[run] = session
	h.mu.Unlock()
}

func (h *FakeHostRuntime) SetConnected(fence ports.HostFence, session ports.SessionID, ok bool) {
	h.mu.Lock()
	if h.connected == nil {
		h.connected = make(map[string]bool)
	}
	h.connected[fmt.Sprintf("%s#%d/%s", fence.HostID, fence.Generation, session)] = ok
	h.mu.Unlock()
}

func (h *FakeHostRuntime) SetErr(err error) {
	h.mu.Lock()
	h.err = err
	h.mu.Unlock()
}

func (h *FakeHostRuntime) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return nil, h.err
	}
	f, ok := h.fences[host]
	if !ok {
		return nil, nil
	}
	cp := f
	return &cp, nil
}

func (h *FakeHostRuntime) SessionForBot(ctx context.Context, bot ports.BotID, host ports.HostID) (*ports.SessionID, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return nil, h.err
	}
	s, ok := h.botSessions[host+"/"+bot]
	if !ok {
		return nil, nil
	}
	return &s, nil
}

func (h *FakeHostRuntime) SessionForRun(ctx context.Context, run ports.RunID) (*ports.SessionID, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return nil, h.err
	}
	s, ok := h.runSessions[run]
	if !ok {
		return nil, nil
	}
	return &s, nil
}

func (h *FakeHostRuntime) IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return false, h.err
	}
	return h.connected[fmt.Sprintf("%s#%d/%s", fence.HostID, fence.Generation, session)], nil
}

type FakeHerdrSubscription struct {
	ch        chan ports.HerdrEvent
	closeOnce sync.Once
}

func NewFakeHerdrSubscription(buf int) *FakeHerdrSubscription {
	if buf <= 0 {
		buf = 16
	}
	return &FakeHerdrSubscription{ch: make(chan ports.HerdrEvent, buf)}
}

func (s *FakeHerdrSubscription) Push(ev ports.HerdrEvent) {
	s.ch <- ev
}

func (s *FakeHerdrSubscription) Events() <-chan ports.HerdrEvent {
	return s.ch
}

func (s *FakeHerdrSubscription) Close() error {
	s.closeOnce.Do(func() { close(s.ch) })
	return nil
}

type RecordedHerdrCall struct {
	Method  string
	Fence   ports.HostFence
	Session ports.SessionID
	PaneID  string
	Target  string
	Source  ports.PaneReadSource
	Lines   uint32
	Text    string
	Keys    []string
}

type FakeHerdrPort struct {
	mu           sync.Mutex
	log          *CallLog
	pong         ports.HerdrPong
	screens      map[string]string
	screenQueue  map[string][]ports.HerdrPaneRead
	ansiScreens  map[string]string
	panes        map[string]ports.HerdrPaneInfo
	agents       map[string]ports.HerdrAgentInfo
	layouts      map[string]ports.HerdrLayoutPane
	procs        map[string][]ports.HerdrProcessInfo
	shells       map[string]ports.HerdrPaneShell
	viewports    map[string]uint32
	workspaces   map[string]ports.HerdrWorkspaceInfo
	workspaceSeq int
	wsPaneSeq    int
	tabs         map[string]ports.HerdrTabInfo
	snapshot     json.RawMessage
	probeSocket  string
	waitOK       bool
	sub          *FakeHerdrSubscription
	calls        []RecordedHerdrCall
	nextErrs     map[string][]error
	defaultErr   error
}

func NewFakeHerdrPort(log *CallLog) *FakeHerdrPort {
	return &FakeHerdrPort{
		log:         log,
		pong:        ports.HerdrPong{OK: true, Version: "fake"},
		screens:     make(map[string]string),
		screenQueue: make(map[string][]ports.HerdrPaneRead),
		ansiScreens: make(map[string]string),
		panes:       make(map[string]ports.HerdrPaneInfo),
		agents:      make(map[string]ports.HerdrAgentInfo),
		layouts:     make(map[string]ports.HerdrLayoutPane),
		procs:       make(map[string][]ports.HerdrProcessInfo),
		shells:      make(map[string]ports.HerdrPaneShell),
		viewports:   make(map[string]uint32),
		workspaces:  make(map[string]ports.HerdrWorkspaceInfo),
		tabs:        make(map[string]ports.HerdrTabInfo),
		waitOK:      true,
		nextErrs:    make(map[string][]error),
	}
}

func (h *FakeHerdrPort) PortMode() ports.Mode { return ports.ModeReplay }

func (h *FakeHerdrPort) SetScreen(paneID, text string) {
	h.mu.Lock()
	if h.screens == nil {
		h.screens = make(map[string]string)
	}
	h.screens[paneID] = text
	h.mu.Unlock()
}

func (h *FakeHerdrPort) EnqueueScreen(paneID string, reads ...ports.HerdrPaneRead) {
	h.mu.Lock()
	if h.screenQueue == nil {
		h.screenQueue = make(map[string][]ports.HerdrPaneRead)
	}
	h.screenQueue[paneID] = append(h.screenQueue[paneID], reads...)
	h.mu.Unlock()
}

func (h *FakeHerdrPort) SetPane(info ports.HerdrPaneInfo) {
	h.mu.Lock()
	if h.panes == nil {
		h.panes = make(map[string]ports.HerdrPaneInfo)
	}
	h.panes[info.ID] = info
	h.mu.Unlock()
}

func (h *FakeHerdrPort) SetAgent(info ports.HerdrAgentInfo) {
	h.mu.Lock()
	if h.agents == nil {
		h.agents = make(map[string]ports.HerdrAgentInfo)
	}
	h.agents[info.Name] = info
	h.mu.Unlock()
}

func (h *FakeHerdrPort) SetSubscription(sub *FakeHerdrSubscription) {
	h.mu.Lock()
	h.sub = sub
	h.mu.Unlock()
}

func (h *FakeHerdrPort) SetSnapshot(snapshot json.RawMessage) {
	h.mu.Lock()
	h.snapshot = append(json.RawMessage(nil), snapshot...)
	h.mu.Unlock()
}

func (h *FakeHerdrPort) SetProbeSocket(socket string) {
	h.mu.Lock()
	h.probeSocket = socket
	h.mu.Unlock()
}

func (h *FakeHerdrPort) EnqueueErr(method string, errs ...error) {
	h.mu.Lock()
	if h.nextErrs == nil {
		h.nextErrs = make(map[string][]error)
	}
	h.nextErrs[method] = append(h.nextErrs[method], errs...)
	h.mu.Unlock()
}

func (h *FakeHerdrPort) SetANSIScreen(paneID, text string) {
	h.mu.Lock()
	h.ansiScreens[paneID] = text
	h.mu.Unlock()
}

func (h *FakeHerdrPort) SetErr(err error) {
	h.mu.Lock()
	h.defaultErr = err
	h.mu.Unlock()
}

func (h *FakeHerdrPort) CallsSnapshot() []RecordedHerdrCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]RecordedHerdrCall, len(h.calls))
	for i, c := range h.calls {
		cp := c
		if len(c.Keys) > 0 {
			cp.Keys = append([]string(nil), c.Keys...)
		}
		out[i] = cp
	}
	return out
}

func (h *FakeHerdrPort) popErrLocked(method string) error {
	if q := h.nextErrs[method]; len(q) > 0 {
		err := q[0]
		h.nextErrs[method] = q[1:]
		return err
	}
	return h.defaultErr
}

func (h *FakeHerdrPort) recordLocked(c RecordedHerdrCall) {
	if len(c.Keys) > 0 {
		c.Keys = append([]string(nil), c.Keys...)
	}
	h.calls = append(h.calls, c)
	h.log.Record("herdr", c.Method, map[string]any{
		"host":    c.Fence.HostID,
		"session": c.Session,
		"pane_id": c.PaneID,
		"target":  c.Target,
		"text":    c.Text,
	})
}

func (h *FakeHerdrPort) Ping(ctx context.Context, fence ports.HostFence) (ports.HerdrPong, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrPong{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "ping", Fence: fence})
	if err := h.popErrLocked("ping"); err != nil {
		return ports.HerdrPong{}, err
	}
	return h.pong, nil
}

func (h *FakeHerdrPort) Subscribe(ctx context.Context, fence ports.HostFence, session ports.SessionID, _ []map[string]any) (ports.HerdrSubscription, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "events.subscribe", Fence: fence, Session: session})
	if err := h.popErrLocked("events.subscribe"); err != nil {
		return nil, err
	}
	if h.sub == nil {
		h.sub = NewFakeHerdrSubscription(16)
	}
	return h.sub, nil
}

func (h *FakeHerdrPort) SessionSnapshot(ctx context.Context, fence ports.HostFence, session ports.SessionID) (json.RawMessage, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "session.snapshot", Fence: fence, Session: session})
	if err := h.popErrLocked("session.snapshot"); err != nil {
		return nil, err
	}
	if h.snapshot == nil {
		return nil, ports.NewPortError(ports.PortUnavailable, "no session.snapshot was set")
	}
	return append(json.RawMessage(nil), h.snapshot...), nil
}

func (h *FakeHerdrPort) PaneList(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) ([]ports.HerdrPaneInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.list", Fence: fence, Session: session})
	if err := h.popErrLocked("pane.list"); err != nil {
		return nil, err
	}
	var out []ports.HerdrPaneInfo
	for _, p := range h.panes {
		if workspaceID == "" || p.WorkspaceID == workspaceID {
			out = append(out, p)
		}
	}
	return out, nil
}

func (h *FakeHerdrPort) PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.get", Fence: fence, Session: session, PaneID: paneID})
	if err := h.popErrLocked("pane.get"); err != nil {
		return nil, err
	}
	p, ok := h.panes[paneID]
	if !ok {
		return nil, nil
	}
	cp := p
	return &cp, nil
}

func (h *FakeHerdrPort) PaneRead(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrPaneRead{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.read", Fence: fence, Session: session, PaneID: paneID, Source: source, Lines: lines})
	if err := h.popErrLocked("pane.read"); err != nil {
		return ports.HerdrPaneRead{}, err
	}
	if q := h.screenQueue[paneID]; len(q) > 0 {
		item := q[0]
		h.screenQueue[paneID] = q[1:]
		return item, nil
	}
	return ports.HerdrPaneRead{Text: h.screens[paneID]}, nil
}

func (h *FakeHerdrPort) PaneReadANSI(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrPaneRead{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.read_ansi", Fence: fence, Session: session, PaneID: paneID, Source: source, Lines: lines})
	if err := h.popErrLocked("pane.read_ansi"); err != nil {
		return ports.HerdrPaneRead{}, err
	}
	return ports.HerdrPaneRead{Text: h.ansiScreens[paneID]}, nil
}

func (h *FakeHerdrPort) PaneViewportRows(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*uint32, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.viewport_rows", Fence: fence, Session: session, PaneID: paneID})
	if err := h.popErrLocked("pane.viewport_rows"); err != nil {
		return nil, err
	}
	v, ok := h.viewports[paneID]
	if !ok {
		return nil, nil
	}
	return &v, nil
}

func (h *FakeHerdrPort) PaneSize(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrLayoutPane, bool, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrLayoutPane{}, false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.size", Fence: fence, Session: session, PaneID: paneID})
	if err := h.popErrLocked("pane.size"); err != nil {
		return ports.HerdrLayoutPane{}, false, err
	}
	lp, ok := h.layouts[paneID]
	return lp, ok, nil
}

func (h *FakeHerdrPort) PaneProcessInfo(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) ([]ports.HerdrProcessInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.process_info", Fence: fence, Session: session, PaneID: paneID})
	if err := h.popErrLocked("pane.process_info"); err != nil {
		return nil, err
	}
	return append([]ports.HerdrProcessInfo(nil), h.procs[paneID]...), nil
}

func (h *FakeHerdrPort) PaneShell(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrPaneShell, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrPaneShell{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.shell", Fence: fence, Session: session, PaneID: paneID})
	if err := h.popErrLocked("pane.shell"); err != nil {
		return ports.HerdrPaneShell{}, err
	}
	s := h.shells[paneID]
	if len(s.ForegroundProcesses) > 0 {
		s.ForegroundProcesses = append([]ports.HerdrProcessInfo(nil), s.ForegroundProcesses...)
	}
	return s, nil
}

func (h *FakeHerdrPort) PaneWaitForOutput(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32, needle string, _ time.Duration) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.wait_for_output", Fence: fence, Session: session, PaneID: paneID, Source: source, Lines: lines, Text: needle})
	if err := h.popErrLocked("pane.wait_for_output"); err != nil {
		return false, err
	}
	return h.waitOK, nil
}

func (h *FakeHerdrPort) PaneSendText(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, text string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.send_text", Fence: fence, Session: session, PaneID: paneID, Text: text})
	return h.popErrLocked("pane.send_text")
}

func (h *FakeHerdrPort) PaneSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, keys []string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.send_keys", Fence: fence, Session: session, PaneID: paneID, Keys: keys})
	return h.popErrLocked("pane.send_keys")
}

func (h *FakeHerdrPort) PaneClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.close", Fence: fence, Session: session, PaneID: paneID})
	if err := h.popErrLocked("pane.close"); err != nil {
		return err
	}
	delete(h.panes, paneID)
	return nil
}

func (h *FakeHerdrPort) PaneFocus(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.focus", Fence: fence, Session: session, PaneID: paneID})
	return h.popErrLocked("pane.focus")
}

func (h *FakeHerdrPort) PaneRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, label string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.rename", Fence: fence, Session: session, PaneID: paneID, Text: label})
	if err := h.popErrLocked("pane.rename"); err != nil {
		return err
	}
	if p, ok := h.panes[paneID]; ok {
		p.Label = label
		h.panes[paneID] = p
	}
	return nil
}

func (h *FakeHerdrPort) PaneSplit(ctx context.Context, fence ports.HostFence, session ports.SessionID, targetPaneID, _, cwd string, _ map[string]string) (ports.HerdrPaneInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrPaneInfo{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.split", Fence: fence, Session: session, PaneID: targetPaneID})
	if err := h.popErrLocked("pane.split"); err != nil {
		return ports.HerdrPaneInfo{}, err
	}
	info := ports.HerdrPaneInfo{ID: fmt.Sprintf("pane-split-%d", len(h.panes)+1), Cwd: cwd}
	if h.panes == nil {
		h.panes = make(map[string]ports.HerdrPaneInfo)
	}
	h.panes[info.ID] = info
	return info, nil
}

func (h *FakeHerdrPort) PaneMoveToNewTab(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, label string) (string, string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "pane.move_to_new_tab", Fence: fence, Session: session, PaneID: paneID, Text: label})
	if err := h.popErrLocked("pane.move_to_new_tab"); err != nil {
		return "", "", err
	}
	return "tab-new", paneID, nil
}

func (h *FakeHerdrPort) AgentList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "agent.list", Fence: fence, Session: session})
	if err := h.popErrLocked("agent.list"); err != nil {
		return nil, err
	}
	out := make([]ports.HerdrAgentInfo, 0, len(h.agents))
	for _, a := range h.agents {
		out = append(out, a)
	}
	return out, nil
}

func (h *FakeHerdrPort) AgentGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "agent.get", Fence: fence, Session: session, Target: target})
	if err := h.popErrLocked("agent.get"); err != nil {
		return nil, err
	}
	a, ok := h.agents[target]
	if !ok {
		return nil, nil
	}
	cp := a
	return &cp, nil
}

func (h *FakeHerdrPort) AgentStart(ctx context.Context, fence ports.HostFence, session ports.SessionID, name, kind, paneID string, _ []string, _ uint64) (ports.HerdrAgentInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "agent.start", Fence: fence, Session: session, PaneID: paneID, Target: name})
	if err := h.popErrLocked("agent.start"); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	info := ports.HerdrAgentInfo{Name: name, Kind: kind, PaneID: paneID, Status: "idle"}
	if h.agents == nil {
		h.agents = make(map[string]ports.HerdrAgentInfo)
	}
	h.agents[name] = info
	return info, nil
}

func (h *FakeHerdrPort) AgentRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, target, name string) (ports.HerdrAgentInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "agent.rename", Fence: fence, Session: session, Target: target, Text: name})
	if err := h.popErrLocked("agent.rename"); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	info := h.agents[target]
	delete(h.agents, target)
	info.Name = name
	if h.agents == nil {
		h.agents = make(map[string]ports.HerdrAgentInfo)
	}
	h.agents[name] = info
	return info, nil
}

func (h *FakeHerdrPort) AgentWait(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string, _ []string, _ uint64) (ports.HerdrAgentInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "agent.wait", Fence: fence, Session: session, Target: target})
	if err := h.popErrLocked("agent.wait"); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	return h.agents[target], nil
}

func (h *FakeHerdrPort) AgentWaitReady(ctx context.Context, fence ports.HostFence, session ports.SessionID, _, target string, _ []string, _ uint64) (ports.HerdrAgentInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "agent.wait_ready", Fence: fence, Session: session, Target: target})
	if err := h.popErrLocked("agent.wait_ready"); err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	return h.agents[target], nil
}

func (h *FakeHerdrPort) AgentSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string, keys []string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "agent.send_keys", Fence: fence, Session: session, Target: target, Keys: keys})
	return h.popErrLocked("agent.send_keys")
}

func (h *FakeHerdrPort) WorkspaceList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrWorkspaceInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "workspace.list", Fence: fence, Session: session})
	if err := h.popErrLocked("workspace.list"); err != nil {
		return nil, err
	}
	out := make([]ports.HerdrWorkspaceInfo, 0, len(h.workspaces))
	for _, w := range h.workspaces {
		out = append(out, w)
	}
	return out, nil
}

func (h *FakeHerdrPort) WorkspaceGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) (*ports.HerdrWorkspaceInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "workspace.get", Fence: fence, Session: session, Target: workspaceID})
	if err := h.popErrLocked("workspace.get"); err != nil {
		return nil, err
	}
	w, ok := h.workspaces[workspaceID]
	if !ok {
		return nil, nil
	}
	cp := w
	return &cp, nil
}

func (h *FakeHerdrPort) WorkspaceCreate(ctx context.Context, fence ports.HostFence, session ports.SessionID, cwd, label string, _ map[string]string) (ports.HerdrWorkspaceInfo, ports.HerdrPaneInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrWorkspaceInfo{}, ports.HerdrPaneInfo{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "workspace.create", Fence: fence, Session: session, Text: label})
	if err := h.popErrLocked("workspace.create"); err != nil {
		return ports.HerdrWorkspaceInfo{}, ports.HerdrPaneInfo{}, err
	}
	h.workspaceSeq = max(h.workspaceSeq, len(h.workspaces)) + 1
	for _, taken := h.workspaces[fmt.Sprintf("ws-%d", h.workspaceSeq)]; taken; _, taken = h.workspaces[fmt.Sprintf("ws-%d", h.workspaceSeq)] {
		h.workspaceSeq++
	}
	h.wsPaneSeq = max(h.wsPaneSeq, len(h.panes)) + 1
	for _, taken := h.panes[fmt.Sprintf("pane-ws-%d", h.wsPaneSeq)]; taken; _, taken = h.panes[fmt.Sprintf("pane-ws-%d", h.wsPaneSeq)] {
		h.wsPaneSeq++
	}
	w := ports.HerdrWorkspaceInfo{ID: fmt.Sprintf("ws-%d", h.workspaceSeq), Label: label}
	p := ports.HerdrPaneInfo{ID: fmt.Sprintf("pane-ws-%d", h.wsPaneSeq), WorkspaceID: w.ID, Cwd: cwd}
	if h.workspaces == nil {
		h.workspaces = make(map[string]ports.HerdrWorkspaceInfo)
	}
	if h.panes == nil {
		h.panes = make(map[string]ports.HerdrPaneInfo)
	}
	h.workspaces[w.ID] = w
	h.panes[p.ID] = p
	return w, p, nil
}

func (h *FakeHerdrPort) TabList(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) ([]ports.HerdrTabInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "tab.list", Fence: fence, Session: session, Target: workspaceID})
	if err := h.popErrLocked("tab.list"); err != nil {
		return nil, err
	}
	var out []ports.HerdrTabInfo
	for _, t := range h.tabs {
		if workspaceID == "" || t.WorkspaceID == workspaceID {
			out = append(out, t)
		}
	}
	return out, nil
}

func (h *FakeHerdrPort) TabCreate(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID, cwd, label string, _ map[string]string) (ports.HerdrPaneInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.HerdrPaneInfo{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "tab.create", Fence: fence, Session: session, Target: workspaceID, Text: label})
	if err := h.popErrLocked("tab.create"); err != nil {
		return ports.HerdrPaneInfo{}, err
	}
	p := ports.HerdrPaneInfo{ID: fmt.Sprintf("pane-tab-%d", len(h.panes)+1), WorkspaceID: workspaceID, Cwd: cwd, Label: label}
	if h.panes == nil {
		h.panes = make(map[string]ports.HerdrPaneInfo)
	}
	h.panes[p.ID] = p
	return p, nil
}

func (h *FakeHerdrPort) TabRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID, label string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "tab.rename", Fence: fence, Session: session, Target: tabID, Text: label})
	if err := h.popErrLocked("tab.rename"); err != nil {
		return err
	}
	if t, ok := h.tabs[tabID]; ok {
		t.Label = label
		h.tabs[tabID] = t
	}
	return nil
}

func (h *FakeHerdrPort) WorkspaceClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "workspace.close", Fence: fence, Session: session, Target: workspaceID})
	if err := h.popErrLocked("workspace.close"); err != nil {
		return err
	}
	delete(h.workspaces, workspaceID)
	for id, p := range h.panes {
		if p.WorkspaceID == workspaceID {
			delete(h.panes, id)
		}
	}
	return nil
}

func (h *FakeHerdrPort) EnsureProbeSession(ctx context.Context, fence ports.HostFence) (ports.SessionID, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "probe_session.ensure", Fence: fence, Session: ports.ProbeSession})
	if fence.HostID != ports.ProbeSessionHost {
		return "", ports.NewPortError(ports.PortInvalidInput, "the probe session only exists on the local host")
	}
	if err := h.popErrLocked("probe_session.ensure"); err != nil {
		return "", err
	}
	return ports.ProbeSession, nil
}

func (h *FakeHerdrPort) ProbeSocket(ctx context.Context, fence ports.HostFence, session ports.SessionID) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "probe_socket", Fence: fence, Session: session})
	if err := h.popErrLocked("probe_socket"); err != nil {
		return "", err
	}
	if h.probeSocket == "" {
		return "", ports.NewPortError(ports.PortUnavailable, "no probe socket was set")
	}
	return h.probeSocket, nil
}

func (h *FakeHerdrPort) TabClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID string) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(RecordedHerdrCall{Method: "tab.close", Fence: fence, Session: session, Target: tabID})
	if err := h.popErrLocked("tab.close"); err != nil {
		return false, err
	}
	_, existed := h.tabs[tabID]
	delete(h.tabs, tabID)
	return existed, nil
}

type FakeRunPaneReader struct {
	mu          sync.Mutex
	plain       map[string]string
	plainQueue  map[string][]string
	styled      map[string]string
	styledQueue map[string][]string
	err         error
}

func NewFakeRunPaneReader() *FakeRunPaneReader {
	return &FakeRunPaneReader{
		plain:       make(map[string]string),
		plainQueue:  make(map[string][]string),
		styled:      make(map[string]string),
		styledQueue: make(map[string][]string),
	}
}

func (r *FakeRunPaneReader) PortMode() ports.Mode { return ports.ModeReplay }

func (r *FakeRunPaneReader) SetPlain(paneID, text string) {
	r.mu.Lock()
	if r.plain == nil {
		r.plain = make(map[string]string)
	}
	r.plain[paneID] = text
	r.mu.Unlock()
}

func (r *FakeRunPaneReader) EnqueuePlain(paneID string, texts ...string) {
	r.mu.Lock()
	if r.plainQueue == nil {
		r.plainQueue = make(map[string][]string)
	}
	r.plainQueue[paneID] = append(r.plainQueue[paneID], texts...)
	r.mu.Unlock()
}

func (r *FakeRunPaneReader) SetStyled(paneID, text string) {
	r.mu.Lock()
	if r.styled == nil {
		r.styled = make(map[string]string)
	}
	r.styled[paneID] = text
	r.mu.Unlock()
}

func (r *FakeRunPaneReader) ReadRunPane(ctx context.Context, bot ports.BotID, _ *ports.SessionID, paneID string, _ ports.PaneReadSource, _ uint32) (*string, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	if q := r.plainQueue[paneID]; len(q) > 0 {
		v := q[0]
		r.plainQueue[paneID] = q[1:]
		return &v, nil
	}
	if v, ok := r.plain[paneID]; ok {
		return &v, nil
	}
	if v, ok := r.plain[bot+"/"+paneID]; ok {
		return &v, nil
	}
	return nil, nil
}

func (r *FakeRunPaneReader) ReadStyledRunPane(ctx context.Context, bot ports.BotID, _ *ports.SessionID, paneID string, _ ports.PaneReadSource, _ uint32) (*string, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	if q := r.styledQueue[paneID]; len(q) > 0 {
		v := q[0]
		r.styledQueue[paneID] = q[1:]
		return &v, nil
	}
	if v, ok := r.styled[paneID]; ok {
		return &v, nil
	}
	if v, ok := r.styled[bot+"/"+paneID]; ok {
		return &v, nil
	}
	return nil, nil
}
