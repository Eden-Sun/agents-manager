package shadow

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type RecordedHerdrWrite struct {
	Seq     uint64          `json:"seq"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Host    ports.HostID    `json:"host,omitempty"`
	Session ports.SessionID `json:"session,omitempty"`
}

type ReplayHerdrSubscription struct {
	ch     chan ports.HerdrEvent
	once   sync.Once
	onDone func()
}

func (s *ReplayHerdrSubscription) Events() <-chan ports.HerdrEvent { return s.ch }

func (s *ReplayHerdrSubscription) Close() error {
	s.once.Do(func() {
		if s.onDone != nil {
			s.onDone()
		}
		close(s.ch)
	})
	return nil
}

type ReplayHerdr struct {
	mu      sync.Mutex
	reads   map[string][]HerdrRPCEntry
	writes  map[string][]HerdrRPCEntry
	intents []RecordedHerdrWrite
	subs    []*ReplayHerdrSubscription
	pending []ports.HerdrEvent
	nextSeq uint64
}

var _ ports.HerdrPort = (*ReplayHerdr)(nil)

func NewReplayHerdr(reads, writes []HerdrRPCEntry) *ReplayHerdr {
	h := &ReplayHerdr{
		reads:  make(map[string][]HerdrRPCEntry),
		writes: make(map[string][]HerdrRPCEntry),
	}
	for _, r := range reads {
		h.reads[r.Method] = append(h.reads[r.Method], r)
	}
	for _, w := range writes {
		h.writes[w.Method] = append(h.writes[w.Method], w)
	}
	return h
}

func (h *ReplayHerdr) PortMode() ports.Mode { return ports.ModeReplay }

func (h *ReplayHerdr) Intents() []RecordedHerdrWrite {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]RecordedHerdrWrite, len(h.intents))
	copy(out, h.intents)
	return out
}

func (h *ReplayHerdr) PushEvent(ev ports.HerdrEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subs) == 0 {
		h.pending = append(h.pending, ev)
		return
	}
	for _, sub := range h.subs {
		select {
		case sub.ch <- ev:
		default:
		}
	}
}

func (h *ReplayHerdr) PushRecordedEvent(entry HerdrEventEntry) {
	ev := ports.HerdrEvent{
		Event: entry.Event,
		Raw:   entry.Data,
	}
	if len(entry.Data) > 0 {
		var fields struct {
			PaneID      string `json:"pane_id"`
			WorkspaceID string `json:"workspace_id"`
			TabID       string `json:"tab_id"`
			Agent       string `json:"agent"`
			Status      string `json:"status"`
		}
		if json.Unmarshal(entry.Data, &fields) == nil {
			ev.PaneID = fields.PaneID
			ev.WorkspaceID = fields.WorkspaceID
			ev.TabID = fields.TabID
			ev.Agent = fields.Agent
			ev.Status = fields.Status
		}
	}
	h.PushEvent(ev)
}

func (h *ReplayHerdr) Subscribe(_ context.Context, _ ports.HostFence, _ ports.SessionID, _ []map[string]any) (ports.HerdrSubscription, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	bufSize := 64
	if len(h.pending) > bufSize {
		bufSize = len(h.pending)
	}
	sub := &ReplayHerdrSubscription{ch: make(chan ports.HerdrEvent, bufSize)}
	sub.onDone = func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		kept := h.subs[:0]
		for _, s := range h.subs {
			if s != sub {
				kept = append(kept, s)
			}
		}
		h.subs = kept
	}
	for _, ev := range h.pending {
		sub.ch <- ev
	}
	h.pending = nil
	h.subs = append(h.subs, sub)
	return sub, nil
}

func (h *ReplayHerdr) popRead(ctx context.Context, method string) (HerdrRPCEntry, error) {
	if err := ctx.Err(); err != nil {
		return HerdrRPCEntry{}, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	q := h.reads[method]
	if len(q) == 0 {
		return HerdrRPCEntry{}, ports.NewPortError(ports.PortUnavailable, fmt.Sprintf("no recorded herdr_read for method %q", method))
	}
	entry := q[0]
	h.reads[method] = q[1:]
	if !entry.OK {
		msg := entry.Error
		if msg == "" {
			msg = fmt.Sprintf("recorded herdr_read error for %q", method)
		}
		return HerdrRPCEntry{}, ports.NewPortError(ports.PortUnavailable, msg)
	}
	return entry, nil
}

func (h *ReplayHerdr) recordWrite(ctx context.Context, fence ports.HostFence, session ports.SessionID, method string, params any) (HerdrRPCEntry, bool, error) {
	if err := ctx.Err(); err != nil {
		return HerdrRPCEntry{}, false, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return HerdrRPCEntry{}, false, ports.NewPortErrorCause(ports.PortInvalidInput, err.Error(), err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextSeq++
	h.intents = append(h.intents, RecordedHerdrWrite{
		Seq:     h.nextSeq,
		Method:  method,
		Params:  raw,
		Host:    fence.HostID,
		Session: session,
	})
	q := h.writes[method]
	if len(q) == 0 {
		return HerdrRPCEntry{}, false, nil
	}
	entry := q[0]
	h.writes[method] = q[1:]
	if !entry.OK {
		msg := entry.Error
		if msg == "" {
			msg = fmt.Sprintf("recorded herdr_write_intent error for %q", method)
		}
		return HerdrRPCEntry{}, true, ports.NewPortError(ports.PortUnavailable, msg)
	}
	return entry, true, nil
}

func unmarshalResult[T any](entry HerdrRPCEntry, fallbackKey string) (T, error) {
	var zero T
	if len(entry.Result) == 0 || string(entry.Result) == "null" {
		return zero, nil
	}
	if err := json.Unmarshal(entry.Result, &zero); err == nil {
		return zero, nil
	}
	if fallbackKey != "" {
		var wrapper map[string]json.RawMessage
		if err := json.Unmarshal(entry.Result, &wrapper); err == nil {
			if inner, ok := wrapper[fallbackKey]; ok {
				if err := json.Unmarshal(inner, &zero); err == nil {
					return zero, nil
				}
			}
		}
	}
	return zero, ports.NewPortError(ports.PortInvalidInput, fmt.Sprintf("decode herdr result for %q", entry.Method))
}

func (h *ReplayHerdr) Ping(ctx context.Context, _ ports.HostFence) (ports.HerdrPong, error) {
	entry, err := h.popRead(ctx, "ping")
	if err != nil {
		return ports.HerdrPong{}, err
	}
	out, err := unmarshalResult[ports.HerdrPong](entry, "")
	if err != nil {
		return ports.HerdrPong{}, err
	}
	if !out.OK && entry.OK {
		out.OK = true
	}
	return out, nil
}

func (h *ReplayHerdr) SessionSnapshot(ctx context.Context, _ ports.HostFence, _ ports.SessionID) (json.RawMessage, error) {
	entry, err := h.popRead(ctx, "session.snapshot")
	if err != nil {
		return nil, err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(entry.Result, &object); err != nil || len(object) == 0 {
		return nil, ports.NewPortError(ports.PortUnavailable, "recorded session.snapshot has no snapshot")
	}
	inner, wrapped := object["snapshot"]
	if !wrapped {
		return entry.Result, nil
	}
	if err := json.Unmarshal(inner, &object); err != nil || string(inner) == "null" {
		return nil, ports.NewPortError(ports.PortUnavailable, "recorded session.snapshot has no snapshot")
	}
	return inner, nil
}

func (h *ReplayHerdr) PaneList(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) ([]ports.HerdrPaneInfo, error) {
	entry, err := h.popRead(ctx, "pane.list")
	if err != nil {
		return nil, err
	}
	return unmarshalResult[[]ports.HerdrPaneInfo](entry, "panes")
}

func (h *ReplayHerdr) PaneGet(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) (*ports.HerdrPaneInfo, error) {
	entry, err := h.popRead(ctx, "pane.get")
	if err != nil {
		return nil, err
	}
	if len(entry.Result) == 0 || string(entry.Result) == "null" {
		return nil, nil
	}
	out, err := unmarshalResult[ports.HerdrPaneInfo](entry, "pane")
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (h *ReplayHerdr) PaneRead(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string, _ ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	entry, err := h.popRead(ctx, "pane.read")
	if err != nil {
		return ports.HerdrPaneRead{}, err
	}
	return unmarshalResult[ports.HerdrPaneRead](entry, "")
}

func (h *ReplayHerdr) PaneReadANSI(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string, _ ports.PaneReadSource, _ uint32) (ports.HerdrPaneRead, error) {
	entry, err := h.popRead(ctx, "pane.read_ansi")
	if err != nil {
		return ports.HerdrPaneRead{}, err
	}
	return unmarshalResult[ports.HerdrPaneRead](entry, "")
}

func (h *ReplayHerdr) PaneViewportRows(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) (*uint32, error) {
	entry, err := h.popRead(ctx, "pane.viewport_rows")
	if err != nil {
		return nil, err
	}
	if len(entry.Result) == 0 || string(entry.Result) == "null" {
		return nil, nil
	}
	var obj struct {
		Rows *uint32 `json:"rows"`
	}
	if err := json.Unmarshal(entry.Result, &obj); err == nil && obj.Rows != nil {
		return obj.Rows, nil
	}
	var n uint32
	if err := json.Unmarshal(entry.Result, &n); err == nil {
		return &n, nil
	}
	return nil, nil
}

func (h *ReplayHerdr) PaneSize(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) (ports.HerdrLayoutPane, bool, error) {
	entry, err := h.popRead(ctx, "pane.size")
	if err != nil {
		return ports.HerdrLayoutPane{}, false, err
	}
	if len(entry.Result) == 0 || string(entry.Result) == "null" {
		return ports.HerdrLayoutPane{}, false, nil
	}
	out, err := unmarshalResult[ports.HerdrLayoutPane](entry, "size")
	if err != nil {
		return ports.HerdrLayoutPane{}, false, err
	}
	return out, true, nil
}

func (h *ReplayHerdr) PaneProcessInfo(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) ([]ports.HerdrProcessInfo, error) {
	shell, err := h.paneProcessInfo(ctx)
	if err != nil {
		return nil, err
	}
	if shell.ForegroundProcesses == nil {
		return []ports.HerdrProcessInfo{}, nil
	}
	return shell.ForegroundProcesses, nil
}

func (h *ReplayHerdr) PaneShell(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) (ports.HerdrPaneShell, error) {
	return h.paneProcessInfo(ctx)
}

func (h *ReplayHerdr) paneProcessInfo(ctx context.Context) (ports.HerdrPaneShell, error) {
	entry, err := h.popRead(ctx, "pane.process_info")
	if err != nil {
		return ports.HerdrPaneShell{}, err
	}
	return decodeProcessInfo(entry)
}

func decodeProcessInfo(entry HerdrRPCEntry) (ports.HerdrPaneShell, error) {
	var out ports.HerdrPaneShell
	if len(entry.Result) == 0 || string(entry.Result) == "null" {
		return out, nil
	}
	info := entry.Result
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(info, &wrapper); err != nil {
		return out, ports.NewPortError(ports.PortInvalidInput, fmt.Sprintf("decode herdr result for %q", entry.Method))
	}
	if inner, ok := wrapper["process_info"]; ok {
		info = inner
	}
	if err := json.Unmarshal(info, &out); err != nil {
		return ports.HerdrPaneShell{}, ports.NewPortError(ports.PortInvalidInput, fmt.Sprintf("decode herdr result for %q", entry.Method))
	}
	return out, nil
}

func (h *ReplayHerdr) PaneWaitForOutput(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string, _ ports.PaneReadSource, _ uint32, _ string, _ time.Duration) (bool, error) {
	entry, err := h.popRead(ctx, "pane.wait_for_output")
	if err != nil {
		return false, err
	}
	var obj struct {
		Matched bool `json:"matched"`
	}
	if err := json.Unmarshal(entry.Result, &obj); err == nil {
		return obj.Matched, nil
	}
	var b bool
	if err := json.Unmarshal(entry.Result, &b); err == nil {
		return b, nil
	}
	return false, nil
}

func (h *ReplayHerdr) PaneSendText(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, text string) error {
	_, _, err := h.recordWrite(ctx, fence, session, "pane.send_text", map[string]any{"pane_id": paneID, "text": text})
	return err
}

func (h *ReplayHerdr) PaneSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, keys []string) error {
	_, _, err := h.recordWrite(ctx, fence, session, "pane.send_keys", map[string]any{"pane_id": paneID, "keys": keys})
	return err
}

func (h *ReplayHerdr) PaneClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error {
	_, _, err := h.recordWrite(ctx, fence, session, "pane.close", map[string]any{"pane_id": paneID})
	return err
}

func (h *ReplayHerdr) PaneFocus(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error {
	_, _, err := h.recordWrite(ctx, fence, session, "pane.focus", map[string]any{"pane_id": paneID})
	return err
}

func (h *ReplayHerdr) PaneRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, label string) error {
	_, _, err := h.recordWrite(ctx, fence, session, "pane.rename", map[string]any{"pane_id": paneID, "label": label})
	return err
}

func (h *ReplayHerdr) PaneSplit(ctx context.Context, fence ports.HostFence, session ports.SessionID, targetPaneID, direction, cwd string, env map[string]string) (ports.HerdrPaneInfo, error) {
	entry, ok, err := h.recordWrite(ctx, fence, session, "pane.split", map[string]any{"pane_id": targetPaneID, "direction": direction, "cwd": cwd, "env": env})
	if err != nil || !ok {
		return ports.HerdrPaneInfo{}, err
	}
	return unmarshalResult[ports.HerdrPaneInfo](entry, "pane")
}

func (h *ReplayHerdr) PaneMoveToNewTab(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, label string) (string, string, error) {
	entry, ok, err := h.recordWrite(ctx, fence, session, "pane.move_to_new_tab", map[string]any{"pane_id": paneID, "label": label})
	if err != nil || !ok {
		return "", "", err
	}
	var out struct {
		TabID  string `json:"tab_id"`
		PaneID string `json:"pane_id"`
	}
	if len(entry.Result) > 0 {
		_ = json.Unmarshal(entry.Result, &out)
	}
	return out.TabID, out.PaneID, nil
}

func (h *ReplayHerdr) AgentList(ctx context.Context, _ ports.HostFence, _ ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	entry, err := h.popRead(ctx, "agent.list")
	if err != nil {
		return nil, err
	}
	return unmarshalResult[[]ports.HerdrAgentInfo](entry, "agents")
}

func (h *ReplayHerdr) AgentGet(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) (*ports.HerdrAgentInfo, error) {
	entry, err := h.popRead(ctx, "agent.get")
	if err != nil {
		return nil, err
	}
	if len(entry.Result) == 0 || string(entry.Result) == "null" {
		return nil, nil
	}
	out, err := unmarshalResult[ports.HerdrAgentInfo](entry, "agent")
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (h *ReplayHerdr) AgentStart(ctx context.Context, fence ports.HostFence, session ports.SessionID, name, kind, paneID string, args []string, timeoutMS uint64) (ports.HerdrAgentInfo, error) {
	entry, ok, err := h.recordWrite(ctx, fence, session, "agent.start", map[string]any{
		"name": name, "kind": kind, "pane_id": paneID, "args": args, "timeout_ms": timeoutMS,
	})
	if err != nil || !ok {
		return ports.HerdrAgentInfo{}, err
	}
	return unmarshalResult[ports.HerdrAgentInfo](entry, "agent")
}

func (h *ReplayHerdr) AgentRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, target, name string) (ports.HerdrAgentInfo, error) {
	entry, ok, err := h.recordWrite(ctx, fence, session, "agent.rename", map[string]any{"target": target, "name": name})
	if err != nil || !ok {
		return ports.HerdrAgentInfo{}, err
	}
	return unmarshalResult[ports.HerdrAgentInfo](entry, "agent")
}

func (h *ReplayHerdr) AgentWait(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string, _ []string, _ uint64) (ports.HerdrAgentInfo, error) {
	entry, err := h.popRead(ctx, "agent.wait")
	if err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	return unmarshalResult[ports.HerdrAgentInfo](entry, "agent")
}

func (h *ReplayHerdr) AgentWaitReady(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _, _ string, _ []string, _ uint64) (ports.HerdrAgentInfo, error) {
	entry, err := h.popRead(ctx, "agent.wait_ready")
	if err != nil {
		return ports.HerdrAgentInfo{}, err
	}
	return unmarshalResult[ports.HerdrAgentInfo](entry, "agent")
}

func (h *ReplayHerdr) AgentSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string, keys []string) error {
	_, _, err := h.recordWrite(ctx, fence, session, "agent.send_keys", map[string]any{"target": target, "keys": keys})
	return err
}

func (h *ReplayHerdr) WorkspaceList(ctx context.Context, _ ports.HostFence, _ ports.SessionID) ([]ports.HerdrWorkspaceInfo, error) {
	entry, err := h.popRead(ctx, "workspace.list")
	if err != nil {
		return nil, err
	}
	return unmarshalResult[[]ports.HerdrWorkspaceInfo](entry, "workspaces")
}

func (h *ReplayHerdr) WorkspaceGet(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) (*ports.HerdrWorkspaceInfo, error) {
	entry, err := h.popRead(ctx, "workspace.get")
	if err != nil {
		return nil, err
	}
	if len(entry.Result) == 0 || string(entry.Result) == "null" {
		return nil, nil
	}
	out, err := unmarshalResult[ports.HerdrWorkspaceInfo](entry, "workspace")
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (h *ReplayHerdr) WorkspaceCreate(ctx context.Context, fence ports.HostFence, session ports.SessionID, cwd, label string, env map[string]string) (ports.HerdrWorkspaceInfo, ports.HerdrPaneInfo, error) {
	entry, ok, err := h.recordWrite(ctx, fence, session, "workspace.create", map[string]any{"cwd": cwd, "label": label, "env": env})
	if err != nil || !ok {
		return ports.HerdrWorkspaceInfo{}, ports.HerdrPaneInfo{}, err
	}
	var out struct {
		WorkspaceID string `json:"workspace_id"`
		PaneID      string `json:"pane_id"`
		TabID       string `json:"tab_id"`
		Label       string `json:"label"`
	}
	if len(entry.Result) > 0 {
		_ = json.Unmarshal(entry.Result, &out)
	}
	ws := ports.HerdrWorkspaceInfo{ID: out.WorkspaceID, Label: out.Label}
	pane := ports.HerdrPaneInfo{ID: out.PaneID, WorkspaceID: out.WorkspaceID, TabID: out.TabID, Label: out.Label, Cwd: cwd}
	return ws, pane, nil
}

func (h *ReplayHerdr) WorkspaceClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) error {
	_, _, err := h.recordWrite(ctx, fence, session, "workspace.close", map[string]any{"workspace_id": workspaceID})
	return err
}

func (h *ReplayHerdr) EnsureProbeSession(ctx context.Context, fence ports.HostFence) (ports.SessionID, error) {
	if fence.HostID != ports.ProbeSessionHost {
		return "", ports.NewPortError(ports.PortInvalidInput, "the probe session only exists on the local host")
	}
	if _, _, err := h.recordWrite(ctx, fence, ports.ProbeSession, "probe_session.ensure", map[string]any{"session": ports.ProbeSession}); err != nil {
		return "", err
	}
	return ports.ProbeSession, nil
}

func (h *ReplayHerdr) ProbeSocket(_ context.Context, fence ports.HostFence, session ports.SessionID) (string, error) {
	return "", ports.NewPortError(ports.PortUnavailable, "replay has no herdr socket for session `"+session+"` on host `"+fence.HostID+"`")
}

func (h *ReplayHerdr) TabList(ctx context.Context, _ ports.HostFence, _ ports.SessionID, _ string) ([]ports.HerdrTabInfo, error) {
	entry, err := h.popRead(ctx, "tab.list")
	if err != nil {
		return nil, err
	}
	return unmarshalResult[[]ports.HerdrTabInfo](entry, "tabs")
}

func (h *ReplayHerdr) TabCreate(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID, cwd, label string, env map[string]string) (ports.HerdrPaneInfo, error) {
	entry, ok, err := h.recordWrite(ctx, fence, session, "tab.create", map[string]any{
		"workspace_id": workspaceID, "cwd": cwd, "label": label, "env": env,
	})
	if err != nil || !ok {
		return ports.HerdrPaneInfo{}, err
	}
	return unmarshalResult[ports.HerdrPaneInfo](entry, "pane")
}

func (h *ReplayHerdr) TabRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID, label string) error {
	_, _, err := h.recordWrite(ctx, fence, session, "tab.rename", map[string]any{"tab_id": tabID, "label": label})
	return err
}

func (h *ReplayHerdr) TabClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID string) (bool, error) {
	entry, ok, err := h.recordWrite(ctx, fence, session, "tab.close", map[string]any{"tab_id": tabID})
	if err != nil || !ok {
		return false, err
	}
	var obj struct {
		Closed bool `json:"closed"`
	}
	if len(entry.Result) > 0 && json.Unmarshal(entry.Result, &obj) == nil {
		return obj.Closed, nil
	}
	return true, nil
}
