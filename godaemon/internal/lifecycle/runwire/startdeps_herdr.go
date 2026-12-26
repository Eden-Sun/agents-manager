package runwire

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fencedHerdr struct {
	ctx     context.Context
	port    ports.HerdrPort
	fence   ports.HostFence
	session ports.SessionID
}

var (
	_ start.HerdrClient  = (*fencedHerdr)(nil)
	_ start.ContextBound = (*fencedHerdr)(nil)
)

func (b *Base) HerdrAt(ctx context.Context, host string, session ports.SessionID, fence *ports.HostFence) (start.HerdrClient, bool) {
	if b.RT.HerdrPort == nil || b.RT.HerdrPort.PortMode() != b.RT.Mode || session == "" {
		return nil, false
	}
	if fence == nil {
		cur, err := b.fence(ctx, host)
		if err != nil || cur == nil {
			return nil, false
		}
		fence = cur
	}
	if fence.HostID != host {
		return nil, false
	}
	if current, err := b.Auth.IsCurrent(ctx, *fence); err != nil || !current {
		return nil, false
	}
	if want, ok := b.SessionForHost(host); !(ok && session == want) && !(host == LocalHost && session == "default") {
		return nil, false
	}
	return &fencedHerdr{ctx: context.WithoutCancel(ctx), port: b.RT.HerdrPort, fence: *fence, session: session}, true
}

func (c *fencedHerdr) Within(ctx context.Context) start.HerdrClient {
	held := *c
	held.ctx = context.WithoutCancel(ctx)
	return &held
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func paneEnv(env any) (map[string]string, error) {
	switch m := env.(type) {
	case nil:
		return nil, nil
	case map[string]string:
		return m, nil
	case map[string]any:
		out := make(map[string]string, len(m))
		for k, v := range m {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("pane env `%s` is not a string", k)
			}
			out[k] = s
		}
		return out, nil
	}
	return nil, fmt.Errorf("pane env has an unsupported type %T", env)
}

func paneInfo(p ports.HerdrPaneInfo) herdr.PaneInfo {
	return herdr.PaneInfo{PaneID: p.ID, WorkspaceID: p.WorkspaceID, TabID: p.TabID, Cwd: optional(p.Cwd), ForegroundCwd: p.ForegroundCwd, Agent: p.Agent}
}

func agentInfo(a ports.HerdrAgentInfo) (herdr.AgentInfo, error) {
	out := herdr.AgentInfo{
		Name: optional(a.Name), Agent: optional(a.Kind), TerminalID: a.TerminalID, TerminalTitleStripped: a.TerminalTitleStripped,
		AgentStatus: herdr.AgentStatus(a.Status), WorkspaceID: a.WorkspaceID, TabID: a.TabID, PaneID: a.PaneID, Cwd: a.Cwd,
	}
	if a.AgentSession != nil {
		raw, err := json.Marshal(a.AgentSession)
		if err != nil {
			return herdr.AgentInfo{}, err
		}
		out.AgentSession = raw
	}
	return out, nil
}

func (c *fencedHerdr) WorkspaceGet(workspaceID string) (*herdr.WorkspaceInfo, error) {
	w, err := c.port.WorkspaceGet(c.ctx, c.fence, c.session, workspaceID)
	if err != nil || w == nil {
		return nil, err
	}
	return &herdr.WorkspaceInfo{WorkspaceID: w.ID, Label: optional(w.Label)}, nil
}

func (c *fencedHerdr) WorkspaceCreate(cwd, label string, env any) (herdr.WorkspaceInfo, herdr.PaneInfo, error) {
	vars, err := paneEnv(env)
	if err != nil {
		return herdr.WorkspaceInfo{}, herdr.PaneInfo{}, err
	}
	w, p, err := c.port.WorkspaceCreate(c.ctx, c.fence, c.session, cwd, label, vars)
	if err != nil {
		return herdr.WorkspaceInfo{}, herdr.PaneInfo{}, err
	}
	return herdr.WorkspaceInfo{WorkspaceID: w.ID, Label: optional(w.Label)}, paneInfo(p), nil
}

func (c *fencedHerdr) WorkspaceClose(workspaceID string) error {
	return c.port.WorkspaceClose(c.ctx, c.fence, c.session, workspaceID)
}

func (c *fencedHerdr) TabCreate(workspaceID, cwd, label string, env any) (herdr.PaneInfo, error) {
	vars, err := paneEnv(env)
	if err != nil {
		return herdr.PaneInfo{}, err
	}
	p, err := c.port.TabCreate(c.ctx, c.fence, c.session, workspaceID, cwd, label, vars)
	if err != nil {
		return herdr.PaneInfo{}, err
	}
	return paneInfo(p), nil
}

func (c *fencedHerdr) TabList(workspaceID string) ([]herdr.TabInfo, error) {
	tabs, err := c.port.TabList(c.ctx, c.fence, c.session, workspaceID)
	if err != nil {
		return nil, err
	}
	out := make([]herdr.TabInfo, len(tabs))
	for i, t := range tabs {
		out[i] = herdr.TabInfo{TabID: t.ID, PaneCount: t.PaneCount}
	}
	return out, nil
}

func (c *fencedHerdr) TabClose(tabID string) (bool, error) {
	return c.port.TabClose(c.ctx, c.fence, c.session, tabID)
}

func (c *fencedHerdr) PaneClose(paneID string) error {
	return c.port.PaneClose(c.ctx, c.fence, c.session, paneID)
}

func (c *fencedHerdr) PaneSendText(paneID, text string) error {
	return c.port.PaneSendText(c.ctx, c.fence, c.session, paneID, text)
}

func (c *fencedHerdr) PaneGet(paneID string) (*herdr.PaneInfo, error) {
	p, err := c.port.PaneGet(c.ctx, c.fence, c.session, paneID)
	if err != nil || p == nil {
		return nil, err
	}
	out := paneInfo(*p)
	return &out, nil
}

func (c *fencedHerdr) AgentStart(name, kind, paneID string, args []string, timeoutMS uint64) (herdr.AgentInfo, error) {
	a, err := c.port.AgentStart(c.ctx, c.fence, c.session, name, kind, paneID, args, timeoutMS)
	if err != nil {
		return herdr.AgentInfo{}, err
	}
	return agentInfo(a)
}

func (c *fencedHerdr) AgentGet(target string) (*herdr.AgentInfo, error) {
	a, err := c.port.AgentGet(c.ctx, c.fence, c.session, target)
	if err != nil || a == nil {
		return nil, err
	}
	out, err := agentInfo(*a)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *fencedHerdr) AgentWaitReady(kind, target string, until []herdr.AgentStatus, timeoutMS uint64) (herdr.AgentInfo, error) {
	names := make([]string, len(until))
	for i, s := range until {
		names[i] = string(s)
	}
	a, err := c.port.AgentWaitReady(c.ctx, c.fence, c.session, kind, target, names, timeoutMS)
	if err != nil {
		return herdr.AgentInfo{}, err
	}
	return agentInfo(a)
}

func (c *fencedHerdr) AgentSendKeys(target string, keys []string) error {
	return c.port.AgentSendKeys(c.ctx, c.fence, c.session, target, keys)
}

func (c *fencedHerdr) agentList() ([]herdr.AgentInfo, error) {
	agents, err := c.port.AgentList(c.ctx, c.fence, c.session)
	if err != nil {
		return nil, err
	}
	out := make([]herdr.AgentInfo, len(agents))
	for i, a := range agents {
		if out[i], err = agentInfo(a); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *fencedHerdr) MusePaneState(ctx context.Context, pane string) (*ports.HerdrPaneInfo, ports.HerdrPaneShell, error) {
	info, err := c.port.PaneGet(ctx, c.fence, c.session, pane)
	if err != nil || info == nil || info.Dead || info.Agent != nil {
		return info, ports.HerdrPaneShell{}, err
	}
	shell, err := c.port.PaneShell(ctx, c.fence, c.session, pane)
	return info, shell, err
}

func (c *fencedHerdr) MuseProbe(ctx context.Context, pane, line, marker string) (string, error) {
	if err := c.port.PaneSendText(ctx, c.fence, c.session, pane, line); err != nil {
		return "", err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return "", fmt.Errorf("muse shim check needs a deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return "", context.DeadlineExceeded
	}
	found, err := c.port.PaneWaitForOutput(ctx, c.fence, c.session, pane, ports.PaneReadRecent, 32, marker, remaining)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("muse shim check produced no result")
	}
	read, err := c.port.PaneRead(ctx, c.fence, c.session, pane, ports.PaneReadRecent, 32)
	return read.Text, err
}

func (c *fencedHerdr) MuseStart(ctx context.Context, name, pane string, args []string, timeoutMS uint64) (herdr.AgentInfo, error) {
	a, err := c.port.AgentStart(ctx, c.fence, c.session, name, "muse", pane, args, timeoutMS)
	if err != nil {
		return herdr.AgentInfo{}, err
	}
	return agentInfo(a)
}
