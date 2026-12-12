package herdrport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeAuthority struct {
	ports.HostAuthority
	stale   bool
	expired bool
	runs    int
}

func (a *fakeAuthority) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	a.runs++
	if a.stale || a.expired {
		return false, ctx.Err()
	}
	return true, fn(ports.WithHeldFence(ctx, fence))
}

func (a *fakeAuthority) IsCurrent(ctx context.Context, _ ports.HostFence) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return !a.stale, nil
}

type fakeRoutes struct {
	host     *herdr.Client
	sessions map[ports.SessionID]*herdr.Client
}

func (r fakeRoutes) HostClient(host ports.HostID) (*herdr.Client, bool) {
	if host != "local" {
		return nil, false
	}
	return r.host, true
}

func (r fakeRoutes) SessionClient(_ ports.HostID, session ports.SessionID) (*herdr.Client, bool) {
	c, ok := r.sessions[session]
	return c, ok
}

type fakeHerdr struct {
	mu     sync.Mutex
	calls  []string
	params []map[string]any
	reply  func(method string, params map[string]any) (any, *[2]string)
	events []map[string]any
}

func (f *fakeHerdr) serve(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "herdrport")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handle(conn)
		}
	}()
	return path
}

func (f *fakeHerdr) handle(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return
	}
	var req struct {
		ID     string         `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if json.Unmarshal([]byte(line), &req) != nil {
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, req.Method)
	f.params = append(f.params, req.Params)
	reply := f.reply
	events := f.events
	f.mu.Unlock()
	write := func(v any) {
		b, _ := json.Marshal(v)
		conn.Write(append(b, '\n'))
	}
	if req.Method == "events.subscribe" {
		write(map[string]any{"id": req.ID, "result": map[string]any{"subscribed": true}})
		for _, ev := range events {
			write(ev)
		}
		time.Sleep(200 * time.Millisecond)
		return
	}
	result, herr := reply(req.Method, req.Params)
	if herr != nil {
		write(map[string]any{"id": req.ID, "error": map[string]string{"code": herr[0], "message": herr[1]}})
		return
	}
	write(map[string]any{"id": req.ID, "result": result})
}

func (f *fakeHerdr) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func agentWire(name string) map[string]any {
	return map[string]any{"name": name, "agent": "codex", "agent_status": "idle", "workspace_id": "w1", "tab_id": "w1:t1", "pane_id": "w1:p1", "cwd": "/repo",
		"terminal_id": "term-1", "agent_session": map[string]any{"agent": "codex", "kind": "id", "value": "sess-1"}}
}

func paneWire() map[string]any {
	return map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "tab_id": "w1:t1", "cwd": "/repo", "foreground_cwd": "/repo/worktree", "agent": "codex", "scroll": map[string]any{"viewport_rows": 40}}
}

func wireReplies(method string, _ map[string]any) (any, *[2]string) {
	switch method {
	case "ping":
		return map[string]any{"version": "0.9.1", "protocol": 3}, nil
	case "pane.list":
		return map[string]any{"panes": []any{paneWire()}}, nil
	case "pane.get":
		return map[string]any{"pane": paneWire()}, nil
	case "pane.read":
		return map[string]any{"read": map[string]any{"pane_id": "w1:p1", "source": "visible", "format": "text", "text": "screen", "revision": 1, "truncated": true}}, nil
	case "pane.layout":
		return map[string]any{"layout": map[string]any{"panes": []any{map[string]any{"pane_id": "w1:p1", "rect": map[string]any{"width": 120, "height": 40}}}}}, nil
	case "pane.process_info":
		return map[string]any{"process_info": map[string]any{"shell_pid": 500, "foreground_processes": []any{map[string]any{"argv": []string{"codex", "--model", "sol"}, "argv0": "codex", "pid": 501}}}}, nil
	case "pane.wait_for_output", "pane.send_text", "pane.send_keys", "pane.close", "pane.focus", "pane.rename", "agent.send_keys", "tab.rename", "tab.close":
		return map[string]any{"ok": true}, nil
	case "pane.split":
		return map[string]any{"pane": paneWire()}, nil
	case "pane.move":
		return map[string]any{"move_result": map[string]any{"pane": map[string]any{"tab_id": "w1:t9"}, "previous_tab_id": "w1:t1"}}, nil
	case "agent.list":
		return map[string]any{"agents": []any{agentWire("a")}}, nil
	case "agent.get", "agent.start", "agent.rename", "agent.wait":
		return map[string]any{"agent": agentWire("a")}, nil
	case "workspace.list":
		return map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj", "pane_count": 1}}}, nil
	case "workspace.get":
		return map[string]any{"workspace": map[string]any{"workspace_id": "w1", "label": "proj", "pane_count": 1}}, nil
	case "workspace.create":
		return map[string]any{"workspace": map[string]any{"workspace_id": "w2", "label": "new", "pane_count": 1}, "root_pane": paneWire()}, nil
	case "tab.list":
		return map[string]any{"tabs": []any{map[string]any{"tab_id": "w1:t1", "pane_count": 2}}}, nil
	case "tab.create":
		return map[string]any{"root_pane": paneWire()}, nil
	}
	return nil, &[2]string{"unknown_method", method}
}

func newPort(t *testing.T, f *fakeHerdr) (*Port, ports.HostFence) {
	t.Helper()
	c := herdr.NewClient(f.serve(t))
	return &Port{Authority: &fakeAuthority{}, Routes: fakeRoutes{host: c, sessions: map[ports.SessionID]*herdr.Client{"s1": c}}}, ports.HostFence{HostID: "local", Generation: 1}
}

func TestEveryPortMethodCallsTheHerdrMethodRustUses(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	p, fence := newPort(t, f)
	ctx := context.Background()
	s := ports.SessionID("s1")
	check := func(want string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", want, err)
		}
		got := f.methods()
		if len(got) == 0 || got[len(got)-1] != want {
			t.Fatalf("want last call %s, got %v", want, got)
		}
	}
	pong, err := p.Ping(ctx, fence)
	check("ping", err)
	if !pong.OK || pong.Version != "0.9.1" {
		t.Fatalf("pong = %+v", pong)
	}
	panes, err := p.PaneList(ctx, fence, s, "w1")
	check("pane.list", err)
	if len(panes) != 1 || panes[0].ID != "w1:p1" || panes[0].Cwd != "/repo" || *panes[0].Agent != "codex" {
		t.Fatalf("panes = %+v", panes)
	}
	pane, err := p.PaneGet(ctx, fence, s, "w1:p1")
	check("pane.get", err)
	if pane == nil || pane.TabID != "w1:t1" || pane.Cwd != "/repo" || pane.ForegroundCwd == nil || *pane.ForegroundCwd != "/repo/worktree" {
		t.Fatalf("pane = %+v", pane)
	}
	read, err := p.PaneRead(ctx, fence, s, "w1:p1", ports.PaneReadVisible, 50)
	check("pane.read", err)
	if read.Text != "screen" || read.PaneID != "w1:p1" || read.Revision != 1 || !read.Truncated {
		t.Fatalf("read = %+v", read)
	}
	_, err = p.PaneReadANSI(ctx, fence, s, "w1:p1", ports.PaneReadRecent, 50)
	check("pane.read", err)
	rows, err := p.PaneViewportRows(ctx, fence, s, "w1:p1")
	check("pane.get", err)
	if rows == nil || *rows != 40 {
		t.Fatalf("rows = %v", rows)
	}
	size, ok, err := p.PaneSize(ctx, fence, s, "w1:p1")
	check("pane.layout", err)
	if !ok || size.Cols != 120 || size.Rows != 40 {
		t.Fatalf("size = %+v %v", size, ok)
	}
	procs, err := p.PaneProcessInfo(ctx, fence, s, "w1:p1")
	check("pane.process_info", err)
	if len(procs) != 1 || procs[0].Command() != "codex --model sol" || *procs[0].PID != 501 {
		t.Fatalf("procs = %+v", procs)
	}
	shell, err := p.PaneShell(ctx, fence, s, "w1:p1")
	check("pane.process_info", err)
	if shell.ShellPID == nil || *shell.ShellPID != 500 || shell.ForegroundProcesses[0].Command() != "codex --model sol" {
		t.Fatalf("shell = %+v", shell)
	}
	matched, err := p.PaneWaitForOutput(ctx, fence, s, "w1:p1", ports.PaneReadVisible, 10, "ok", time.Second)
	check("pane.wait_for_output", err)
	if !matched {
		t.Fatal("matched")
	}
	check("pane.send_text", p.PaneSendText(ctx, fence, s, "w1:p1", "hi"))
	check("pane.send_keys", p.PaneSendKeys(ctx, fence, s, "w1:p1", []string{"Enter"}))
	check("pane.close", p.PaneClose(ctx, fence, s, "w1:p1"))
	check("pane.focus", p.PaneFocus(ctx, fence, s, "w1:p1"))
	check("pane.rename", p.PaneRename(ctx, fence, s, "w1:p1", "x"))
	split, err := p.PaneSplit(ctx, fence, s, "w1:p1", "right", "/repo", map[string]string{"A": "1"})
	check("pane.split", err)
	if split.ID != "w1:p1" {
		t.Fatalf("split = %+v", split)
	}
	tab, prev, err := p.PaneMoveToNewTab(ctx, fence, s, "w1:p1", "solo")
	check("pane.move", err)
	if tab != "w1:t9" || prev != "w1:t1" {
		t.Fatalf("move = %s %s", tab, prev)
	}
	agents, err := p.AgentList(ctx, fence, s)
	check("agent.list", err)
	want := ports.HerdrAgentInfo{Name: "a", Kind: "codex", PaneID: "w1:p1", WorkspaceID: "w1", TabID: "w1:t1", Status: "idle", Cwd: strp("/repo"), TerminalID: strp("term-1"), AgentSession: &ports.HerdrAgentSession{Kind: strp("id"), Value: "sess-1"}}
	if len(agents) != 1 || !reflect.DeepEqual(agents[0], want) {
		t.Fatalf("agents = %+v", agents)
	}
	got, err := p.AgentGet(ctx, fence, s, "a")
	check("agent.get", err)
	if got == nil || got.Name != "a" {
		t.Fatalf("agent = %+v", got)
	}
	_, err = p.AgentStart(ctx, fence, s, "a", "codex", "w1:p1", []string{"--x"}, 1000)
	check("agent.start", err)
	_, err = p.AgentRename(ctx, fence, s, "w1:p1", "b")
	check("agent.rename", err)
	_, err = p.AgentWait(ctx, fence, s, "a", []string{"idle"}, 1000)
	check("agent.wait", err)
	_, err = p.AgentWaitReady(ctx, fence, s, "claude", "a", []string{"idle"}, 1000)
	check("agent.wait", err)
	check("agent.send_keys", p.AgentSendKeys(ctx, fence, s, "a", []string{"Escape"}))
	ws, err := p.WorkspaceList(ctx, fence, s)
	check("workspace.list", err)
	if len(ws) != 1 || ws[0].ID != "w1" || ws[0].Label != "proj" {
		t.Fatalf("ws = %+v", ws)
	}
	w, err := p.WorkspaceGet(ctx, fence, s, "w1")
	check("workspace.get", err)
	if w == nil || w.ID != "w1" {
		t.Fatalf("w = %+v", w)
	}
	nw, root, err := p.WorkspaceCreate(ctx, fence, s, "/repo", "new", nil)
	check("workspace.create", err)
	if nw.ID != "w2" || root.ID != "w1:p1" {
		t.Fatalf("created = %+v %+v", nw, root)
	}
	tabs, err := p.TabList(ctx, fence, s, "w1")
	check("tab.list", err)
	if len(tabs) != 1 || tabs[0].ID != "w1:t1" || tabs[0].WorkspaceID != "w1" || tabs[0].PaneCount != 2 {
		t.Fatalf("tabs = %+v", tabs)
	}
	_, err = p.TabCreate(ctx, fence, s, "w1", "/repo", "t", nil)
	check("tab.create", err)
	check("tab.rename", p.TabRename(ctx, fence, s, "w1:t1", "x"))
	closed, err := p.TabClose(ctx, fence, s, "w1:t1")
	check("tab.close", err)
	if !closed {
		t.Fatal("closed")
	}
}

func strp(s string) *string { return &s }

func TestFenceAndSessionAreCheckedBeforeAnyCall(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	p, fence := newPort(t, f)
	ctx := context.Background()
	kind := func(err error) ports.PortErrorKind {
		var pe *ports.PortError
		if !errors.As(err, &pe) {
			t.Fatalf("not a port error: %v", err)
		}
		return pe.Kind
	}
	if _, err := p.PaneList(ctx, ports.HostFence{HostID: "mac2", Generation: 1}, "s1", ""); kind(err) != ports.PortNotFound {
		t.Fatalf("unknown host: %v", err)
	}
	if _, err := p.PaneList(ctx, fence, "other", ""); kind(err) != ports.PortConflict {
		t.Fatalf("session not current: %v", err)
	}
	p.Authority.(*fakeAuthority).stale = true
	if _, err := p.PaneList(ctx, fence, "s1", ""); kind(err) != ports.PortConflict {
		t.Fatalf("stale fence: %v", err)
	}
	if _, err := p.Ping(ctx, fence); kind(err) != ports.PortConflict {
		t.Fatalf("stale ping: %v", err)
	}
	if len(f.methods()) != 0 {
		t.Fatalf("nothing reaches herdr: %v", f.methods())
	}
	var zero *Port
	if _, err := zero.PaneList(ctx, fence, "s1", ""); kind(err) != ports.PortUnavailable {
		t.Fatalf("unwired: %v", err)
	}
}

func TestHerdrErrorsStayClassifiableThroughThePort(t *testing.T) {
	f := &fakeHerdr{reply: func(method string, _ map[string]any) (any, *[2]string) {
		switch method {
		case "pane.get", "workspace.get", "agent.get":
			return nil, &[2]string{"pane_not_found", "gone"}
		case "tab.close":
			return nil, &[2]string{"tab_not_found", "gone"}
		}
		return nil, &[2]string{"busy", "no"}
	}}
	p, fence := newPort(t, f)
	ctx := context.Background()
	if pane, err := p.PaneGet(ctx, fence, "s1", "x"); err != nil || pane != nil {
		t.Fatalf("a missing pane is nil, not an error: %v %v", pane, err)
	}
	if w, err := p.WorkspaceGet(ctx, fence, "s1", "x"); err != nil || w != nil {
		t.Fatalf("missing workspace: %v %v", w, err)
	}
	if a, err := p.AgentGet(ctx, fence, "s1", "x"); err != nil || a != nil {
		t.Fatalf("missing agent: %v %v", a, err)
	}
	if ok, err := p.TabClose(ctx, fence, "s1", "x"); err != nil || ok {
		t.Fatalf("missing tab: %v %v", ok, err)
	}
	err := p.PaneSendKeys(ctx, fence, "s1", "w1:p1", []string{"Enter"})
	var pe *ports.PortError
	var he *herdr.HerdrError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable || !errors.As(err, &he) || he.Code != "busy" || !herdr.NeverApplied(err) {
		t.Fatalf("a herdr refusal is unavailable and still never-applied: %v", err)
	}

	dead := herdr.NewClient(filepath.Join(t.TempDir(), "missing.sock"))
	q := &Port{Authority: &fakeAuthority{}, Routes: fakeRoutes{host: dead, sessions: map[ports.SessionID]*herdr.Client{"s1": dead}}}
	err = q.PaneSendText(ctx, fence, "s1", "w1:p1", "hi")
	var un *herdr.HerdrUnreachable
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable || !errors.As(err, &un) || !herdr.NeverApplied(err) {
		t.Fatalf("an unreachable socket is unavailable and never-applied: %v", err)
	}
}

func TestSubscribeConvertsEventsAndCloses(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies, events: []map[string]any{
		{"event": "pane.agent_status_changed", "data": map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "tab_id": "w1:t1", "agent": "codex", "status": "working"}},
	}}
	p, fence := newPort(t, f)
	sub, err := p.Subscribe(context.Background(), fence, "s1", []map[string]any{{"type": "pane.agent_status_changed"}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-sub.Events():
		if ev.Event != "pane.agent_status_changed" || ev.PaneID != "w1:p1" || ev.Agent != "codex" || ev.Status != "working" || len(ev.Raw) == 0 {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	if err := sub.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sub.Close(); err != nil {
		t.Fatal("close twice")
	}
	select {
	case _, ok := <-sub.Events():
		if ok {
			t.Fatal("no events after close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("events channel stays open after close")
	}
}

func TestACallOutsideTheFenceTakesItAndAnExpiredFenceSendsNothing(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	p, fence := newPort(t, f)
	a := p.Authority.(*fakeAuthority)
	ctx := context.Background()
	if _, err := p.PaneList(ctx, fence, "s1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Ping(ctx, fence); err != nil {
		t.Fatal(err)
	}
	if a.runs != 2 || len(f.methods()) != 2 {
		t.Fatalf("each call outside a fence takes it once: runs=%d methods=%v", a.runs, f.methods())
	}
	a.expired = true
	var pe *ports.PortError
	if _, err := p.PaneList(ctx, fence, "s1", ""); !errors.As(err, &pe) || pe.Kind != ports.PortConflict || pe.Message != "host `local` fence expired" {
		t.Fatalf("expired fence = %v", err)
	}
	if err := p.PaneSendKeys(ctx, fence, "s1", "p1", []string{"Enter"}); !errors.As(err, &pe) || pe.Kind != ports.PortConflict {
		t.Fatalf("expired fence on a write = %v", err)
	}
	if _, err := p.Ping(ctx, fence); !errors.As(err, &pe) || pe.Kind != ports.PortConflict {
		t.Fatalf("expired fence on ping = %v", err)
	}
	if len(f.methods()) != 2 {
		t.Fatalf("an expired fence sends nothing: %v", f.methods())
	}
}

func TestACallInsideTheHeldFenceDoesNotTakeItAgain(t *testing.T) {
	f := &fakeHerdr{reply: wireReplies}
	p, fence := newPort(t, f)
	a := p.Authority.(*fakeAuthority)
	ran, err := a.RunIfCurrent(context.Background(), fence, func(ctx context.Context) error {
		a.expired = true
		if _, err := p.PaneList(ctx, fence, "s1", ""); err != nil {
			return err
		}
		other := fence
		other.Generation++
		if _, err := p.PaneList(ctx, other, "s1", ""); err == nil {
			return errors.New("a different generation is not the held fence")
		}
		return nil
	})
	if !ran || err != nil {
		t.Fatal(ran, err)
	}
	if a.runs != 2 {
		t.Fatalf("held fence reused, another generation takes its own: runs=%d", a.runs)
	}
	if len(f.methods()) != 1 {
		t.Fatalf("methods = %v", f.methods())
	}
}

func TestEveryKeyAndCloseEntryReportsAnExpiredFenceAndSendsNothing(t *testing.T) {
	cases := []struct {
		name string
		call func(p *Port, ctx context.Context, fence ports.HostFence) error
	}{
		{"PaneSendText", func(p *Port, ctx context.Context, fence ports.HostFence) error {
			return p.PaneSendText(ctx, fence, "s1", "w1:p1", "hi")
		}},
		{"PaneSendKeys", func(p *Port, ctx context.Context, fence ports.HostFence) error {
			return p.PaneSendKeys(ctx, fence, "s1", "w1:p1", []string{"Enter"})
		}},
		{"AgentSendKeys", func(p *Port, ctx context.Context, fence ports.HostFence) error {
			return p.AgentSendKeys(ctx, fence, "s1", "a", []string{"Escape"})
		}},
		{"PaneClose", func(p *Port, ctx context.Context, fence ports.HostFence) error {
			return p.PaneClose(ctx, fence, "s1", "w1:p1")
		}},
		{"WorkspaceClose", func(p *Port, ctx context.Context, fence ports.HostFence) error {
			return p.WorkspaceClose(ctx, fence, "s1", "w1")
		}},
		{"TabClose", func(p *Port, ctx context.Context, fence ports.HostFence) error {
			closed, err := p.TabClose(ctx, fence, "s1", "w1:t1")
			if closed {
				return errors.New("an expired fence reported the tab as closed")
			}
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeHerdr{reply: wireReplies}
			p, fence := newPort(t, f)
			a := p.Authority.(*fakeAuthority)
			a.expired = true
			before := len(f.methods())
			err := tc.call(p, context.Background(), fence)
			var pe *ports.PortError
			if !errors.As(err, &pe) || pe.Kind != ports.PortConflict || pe.Message != "host `local` fence expired" {
				t.Fatalf("expired fence = %v", err)
			}
			if a.runs != 1 {
				t.Fatalf("the call takes the fence once: runs=%d", a.runs)
			}
			if got := f.methods(); len(got) != before {
				t.Fatalf("an expired fence sends nothing: %v", got[before:])
			}
		})
	}
}
