package herdrport

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Routes interface {
	HostClient(host ports.HostID) (*herdr.Client, bool)
	SessionClient(host ports.HostID, session ports.SessionID) (*herdr.Client, bool)
}

type Authority interface {
	ports.HostAuthority
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

type Port struct {
	Authority Authority
	Routes    Routes
	Probe     ProbeServer
}

var _ ports.HerdrPort = (*Port)(nil)

func (p *Port) PortMode() ports.Mode { return ports.ModeLive }

func (p *Port) current(ctx context.Context, fence ports.HostFence) error {
	if p == nil || p.Authority == nil || p.Routes == nil {
		return ports.NewPortError(ports.PortUnavailable, "herdr port is not wired")
	}
	if _, ok := p.Routes.HostClient(fence.HostID); !ok {
		return ports.NewPortError(ports.PortNotFound, fmt.Sprintf("host `%s` is not configured", fence.HostID))
	}
	current, err := p.Authority.IsCurrent(ctx, fence)
	if err != nil {
		return err
	}
	if !current {
		return ports.NewPortError(ports.PortConflict, fmt.Sprintf("host `%s` fence is stale", fence.HostID))
	}
	return nil
}

func (p *Port) client(ctx context.Context, fence ports.HostFence, session ports.SessionID) (*herdr.Client, error) {
	if err := p.current(ctx, fence); err != nil {
		return nil, err
	}
	c, ok := p.Routes.SessionClient(fence.HostID, session)
	if !ok || c == nil {
		return nil, ports.NewPortError(ports.PortConflict, fmt.Sprintf("session `%s` is not current for host `%s`", session, fence.HostID))
	}
	return c, nil
}

func unavailable(err error) error {
	if err == nil {
		return nil
	}
	return ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
}

func inFence[T any](p *Port, ctx context.Context, fence ports.HostFence, rpc func() (T, error)) (T, error) {
	var zero T
	if ports.HoldsFence(ctx, fence) {
		out, err := rpc()
		if err != nil {
			return zero, unavailable(err)
		}
		return out, nil
	}
	var out T
	var rpcErr error
	ran, err := p.Authority.RunIfCurrent(ctx, fence, func(context.Context) error {
		out, rpcErr = rpc()
		return nil
	})
	if err != nil {
		return zero, err
	}
	if !ran {
		return zero, ports.NewPortError(ports.PortConflict, fmt.Sprintf("host `%s` fence expired", fence.HostID))
	}
	if rpcErr != nil {
		return zero, unavailable(rpcErr)
	}
	return out, nil
}

func call[T any](p *Port, ctx context.Context, fence ports.HostFence, session ports.SessionID, fn func(*herdr.Client) (T, error)) (T, error) {
	var zero T
	c, err := p.client(ctx, fence, session)
	if err != nil {
		return zero, err
	}
	return inFence(p, ctx, fence, func() (T, error) { return fn(c) })
}

func do(p *Port, ctx context.Context, fence ports.HostFence, session ports.SessionID, fn func(*herdr.Client) error) error {
	_, err := call(p, ctx, fence, session, func(c *herdr.Client) (struct{}, error) { return struct{}{}, fn(c) })
	return err
}

func (p *Port) Ping(ctx context.Context, fence ports.HostFence) (ports.HerdrPong, error) {
	if err := p.current(ctx, fence); err != nil {
		return ports.HerdrPong{}, err
	}
	c, _ := p.Routes.HostClient(fence.HostID)
	if c == nil {
		return ports.HerdrPong{}, ports.NewPortError(ports.PortUnavailable, fmt.Sprintf("host `%s` has no herdr connection", fence.HostID))
	}
	pong, err := inFence(p, ctx, fence, c.Ping)
	if err != nil {
		return ports.HerdrPong{}, err
	}
	return ports.HerdrPong{OK: true, Version: pong.Version}, nil
}

func (p *Port) Subscribe(ctx context.Context, fence ports.HostFence, session ports.SessionID, subscriptions []map[string]any) (ports.HerdrSubscription, error) {
	sub, err := call(p, ctx, fence, session, func(c *herdr.Client) (*herdr.Subscription, error) { return c.Subscribe(subscriptions) })
	if err != nil {
		return nil, err
	}
	return newSubscription(sub), nil
}

func (p *Port) SessionSnapshot(ctx context.Context, fence ports.HostFence, session ports.SessionID) (json.RawMessage, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (json.RawMessage, error) { return c.SessionSnapshotContext(ctx) })
}

func (p *Port) PaneList(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) ([]ports.HerdrPaneInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) ([]ports.HerdrPaneInfo, error) {
		panes, err := c.PaneListContext(ctx, workspaceID)
		return mapSlice(panes, paneInfo), err
	})
}

func (p *Port) PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (*ports.HerdrPaneInfo, error) {
		pane, err := c.PaneGetContext(ctx, paneID)
		if err != nil || pane == nil {
			return nil, err
		}
		out := paneInfo(*pane)
		return &out, nil
	})
}

func (p *Port) PaneRead(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrPaneRead, error) {
		r, err := c.PaneReadContext(ctx, paneID, source.String(), lines)
		return paneRead(r), err
	})
}

func (p *Port) PaneReadANSI(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrPaneRead, error) {
		r, err := c.PaneReadANSIContext(ctx, paneID, source.String(), lines)
		return paneRead(r), err
	})
}

func (p *Port) PaneViewportRows(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*uint32, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (*uint32, error) { return c.PaneViewportRowsContext(ctx, paneID) })
}

func (p *Port) PaneSize(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrLayoutPane, bool, error) {
	type sized struct {
		pane ports.HerdrLayoutPane
		ok   bool
	}
	out, err := call(p, ctx, fence, session, func(c *herdr.Client) (sized, error) {
		l, ok, err := c.PaneSizeContext(ctx, paneID)
		return sized{ports.HerdrLayoutPane{PaneID: l.PaneID, Cols: l.Width, Rows: l.Height}, ok}, err
	})
	return out.pane, out.ok, err
}

func (p *Port) PaneProcessInfo(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) ([]ports.HerdrProcessInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) ([]ports.HerdrProcessInfo, error) {
		procs, err := c.PaneProcessInfoContext(ctx, paneID)
		if err != nil {
			return nil, err
		}
		return mapSlice(procs, processInfo), nil
	})
}

func (p *Port) PaneShell(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrPaneShell, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrPaneShell, error) {
		s, err := c.PaneShellContext(ctx, paneID)
		return ports.HerdrPaneShell{ShellPID: s.ShellPID, ForegroundProcesses: mapSlice(s.ForegroundProcesses, processInfo)}, err
	})
}

func (p *Port) PaneWaitForOutput(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32, needle string, timeout time.Duration) (bool, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (bool, error) {
		return c.PaneWaitForOutputContext(ctx, paneID, source.String(), lines, needle, timeout)
	})
}

func (p *Port) PaneSendText(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, text string) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error { return c.PaneSendTextContext(ctx, paneID, text) })
}

func (p *Port) PaneSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, keys []string) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error { return c.PaneSendKeys(paneID, keys) })
}

func (p *Port) PaneClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error { return c.PaneClose(paneID) })
}

func (p *Port) PaneFocus(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error { return c.PaneFocus(paneID) })
}

func (p *Port) PaneRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, label string) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error { return c.PaneRename(paneID, label) })
}

func (p *Port) PaneSplit(ctx context.Context, fence ports.HostFence, session ports.SessionID, targetPaneID, direction, cwd string, env map[string]string) (ports.HerdrPaneInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrPaneInfo, error) {
		pane, err := c.PaneSplit(targetPaneID, direction, cwd, env)
		return paneInfo(pane), err
	})
}

func (p *Port) PaneMoveToNewTab(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, label string) (string, string, error) {
	type moved struct{ tab, pane string }
	out, err := call(p, ctx, fence, session, func(c *herdr.Client) (moved, error) {
		tab, pane, err := c.PaneMoveToNewTab(paneID, label)
		return moved{tab, pane}, err
	})
	return out.tab, out.pane, err
}

func (p *Port) AgentList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) ([]ports.HerdrAgentInfo, error) {
		agents, err := c.AgentListContext(ctx)
		return mapSlice(agents, agentInfo), err
	})
}

func (p *Port) AgentGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string) (*ports.HerdrAgentInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (*ports.HerdrAgentInfo, error) {
		a, err := c.AgentGetContext(ctx, target)
		if err != nil || a == nil {
			return nil, err
		}
		out := agentInfo(*a)
		return &out, nil
	})
}

func (p *Port) AgentStart(ctx context.Context, fence ports.HostFence, session ports.SessionID, name, kind, paneID string, args []string, timeoutMS uint64) (ports.HerdrAgentInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrAgentInfo, error) {
		a, err := c.AgentStartContext(ctx, name, kind, paneID, args, timeoutMS)
		return agentInfo(a), err
	})
}

func (p *Port) AgentRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, target, name string) (ports.HerdrAgentInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrAgentInfo, error) {
		a, err := c.AgentRename(target, name)
		return agentInfo(a), err
	})
}

func (p *Port) AgentWait(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string, until []string, timeoutMS uint64) (ports.HerdrAgentInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrAgentInfo, error) {
		a, err := c.AgentWaitContext(ctx, target, statuses(until), timeoutMS)
		return agentInfo(a), err
	})
}

func (p *Port) AgentWaitReady(ctx context.Context, fence ports.HostFence, session ports.SessionID, kind, target string, until []string, timeoutMS uint64) (ports.HerdrAgentInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrAgentInfo, error) {
		a, err := c.AgentWaitReadyContext(ctx, kind, target, statuses(until), timeoutMS)
		return agentInfo(a), err
	})
}

func (p *Port) AgentPrompt(ctx context.Context, fence ports.HostFence, session ports.SessionID, target, text string, timeout time.Duration) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error {
		return c.AgentPrompt(ctx, target, text, timeout)
	})
}

func (p *Port) AgentSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string, keys []string) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error { return c.AgentSendKeys(target, keys) })
}

func (p *Port) WorkspaceList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrWorkspaceInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) ([]ports.HerdrWorkspaceInfo, error) {
		ws, err := c.WorkspaceListContext(ctx)
		return mapSlice(ws, workspaceInfo), err
	})
}

func (p *Port) WorkspaceGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) (*ports.HerdrWorkspaceInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (*ports.HerdrWorkspaceInfo, error) {
		w, err := c.WorkspaceGetContext(ctx, workspaceID)
		if err != nil || w == nil {
			return nil, err
		}
		out := workspaceInfo(*w)
		return &out, nil
	})
}

func (p *Port) WorkspaceCreate(ctx context.Context, fence ports.HostFence, session ports.SessionID, cwd, label string, env map[string]string) (ports.HerdrWorkspaceInfo, ports.HerdrPaneInfo, error) {
	type created struct {
		ws   ports.HerdrWorkspaceInfo
		pane ports.HerdrPaneInfo
	}
	out, err := call(p, ctx, fence, session, func(c *herdr.Client) (created, error) {
		ws, pane, err := c.WorkspaceCreate(cwd, label, env)
		return created{workspaceInfo(ws), paneInfo(pane)}, err
	})
	return out.ws, out.pane, err
}

func (p *Port) TabList(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) ([]ports.HerdrTabInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) ([]ports.HerdrTabInfo, error) {
		tabs, err := c.TabListContext(ctx, workspaceID)
		return mapSlice(tabs, func(t herdr.TabInfo) ports.HerdrTabInfo {
			return ports.HerdrTabInfo{ID: t.TabID, WorkspaceID: workspaceID, PaneCount: t.PaneCount}
		}), err
	})
}

func (p *Port) TabCreate(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID, cwd, label string, env map[string]string) (ports.HerdrPaneInfo, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (ports.HerdrPaneInfo, error) {
		pane, err := c.TabCreate(workspaceID, cwd, label, env)
		return paneInfo(pane), err
	})
}

func (p *Port) TabRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID, label string) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error { return c.TabRename(tabID, label) })
}

func (p *Port) TabClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID string) (bool, error) {
	return call(p, ctx, fence, session, func(c *herdr.Client) (bool, error) { return c.TabClose(tabID) })
}

func mapSlice[A, B any](in []A, f func(A) B) []B {
	if in == nil {
		return nil
	}
	out := make([]B, len(in))
	for i, v := range in {
		out[i] = f(v)
	}
	return out
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func statuses(until []string) []herdr.AgentStatus {
	out := make([]herdr.AgentStatus, len(until))
	for i, s := range until {
		out[i] = herdr.AgentStatus(s)
	}
	return out
}

func processInfo(p herdr.ProcessInfo) ports.HerdrProcessInfo {
	return ports.HerdrProcessInfo{Argv: p.Argv, Argv0: p.Argv0, PID: p.Pid}
}

func paneInfo(p herdr.PaneInfo) ports.HerdrPaneInfo {
	out := ports.HerdrPaneInfo{ID: p.PaneID, WorkspaceID: p.WorkspaceID, TabID: p.TabID, Cwd: deref(p.Cwd), ForegroundCwd: p.ForegroundCwd, Agent: p.Agent}
	if p.AgentStatus != nil {
		status := string(*p.AgentStatus)
		out.AgentStatus = &status
	}
	return out
}

func paneRead(r herdr.PaneRead) ports.HerdrPaneRead {
	return ports.HerdrPaneRead{Text: r.Text, PaneID: r.PaneID, Source: r.Source, Format: r.Format, Revision: r.Revision, Truncated: r.Truncated}
}

func workspaceInfo(w herdr.WorkspaceInfo) ports.HerdrWorkspaceInfo {
	return ports.HerdrWorkspaceInfo{ID: w.WorkspaceID, Label: deref(w.Label)}
}

func agentInfo(a herdr.AgentInfo) ports.HerdrAgentInfo {
	out := ports.HerdrAgentInfo{
		Name:                  deref(a.Name),
		Kind:                  deref(a.Agent),
		PaneID:                a.PaneID,
		WorkspaceID:           a.WorkspaceID,
		TabID:                 a.TabID,
		Status:                string(a.AgentStatus),
		TerminalTitleStripped: a.TerminalTitleStripped,
		TerminalID:            a.TerminalID,
		Cwd:                   a.Cwd,
	}
	if len(a.AgentSession) > 0 && string(a.AgentSession) != "null" {
		var s ports.HerdrAgentSession
		if json.Unmarshal(a.AgentSession, &s) == nil {
			out.AgentSession = &s
		}
	}
	return out
}
