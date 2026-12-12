package quota

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type grokHerdr struct {
	ctx  context.Context
	pane HerdrProbePane
}

var _ ProbeHerdr = grokHerdr{}

func (c HerdrProbeClients) GrokClient(ctx context.Context, fence ports.HostFence) (ProbeClient, error) {
	got, err := c.ClientForFence(ctx, fence.HostID, fence)
	if err != nil {
		return ProbeClient{}, err
	}
	pane, ok := got.(HerdrProbePane)
	if !ok {
		return ProbeClient{}, fmt.Errorf("grok probe: unexpected probe pane %T", got)
	}
	return ProbeClient{Herdr: grokHerdr{ctx: ctx, pane: pane}, Socket: pane.SocketPath}, nil
}

func (g grokHerdr) WorkspaceCreate(cwd, label string, env any) (herdr.WorkspaceInfo, herdr.PaneInfo, error) {
	vars, ok := env.(map[string]string)
	if !ok {
		return herdr.WorkspaceInfo{}, herdr.PaneInfo{}, fmt.Errorf("grok probe: unexpected workspace env %T", env)
	}
	ws, pane, err := g.pane.WorkspaceCreate(g.ctx, cwd, label, vars)
	return herdr.WorkspaceInfo{WorkspaceID: ws}, herdr.PaneInfo{PaneID: pane, WorkspaceID: ws}, err
}

func (g grokHerdr) WorkspaceClose(workspaceID string) error {
	return g.pane.WorkspaceClose(context.WithoutCancel(g.ctx), workspaceID)
}

func (g grokHerdr) AgentStart(name, kind, paneID string, args []string, timeoutMS uint64) (herdr.AgentInfo, error) {
	info, err := g.pane.Herdr.AgentStart(g.ctx, g.pane.Fence, g.pane.Session, name, kind, paneID, args, timeoutMS)
	return herdr.AgentInfo{PaneID: info.PaneID, WorkspaceID: info.WorkspaceID, AgentStatus: herdr.AgentStatus(info.Status)}, err
}

func (g grokHerdr) PaneGet(paneID string) (*herdr.PaneInfo, error) {
	info, err := g.pane.Herdr.PaneGet(g.ctx, g.pane.Fence, g.pane.Session, paneID)
	if err != nil || info == nil {
		return nil, err
	}
	out := herdr.PaneInfo{PaneID: info.ID, WorkspaceID: info.WorkspaceID, TabID: info.TabID, Agent: info.Agent}
	if info.AgentStatus != nil {
		status := herdr.AgentStatus(*info.AgentStatus)
		out.AgentStatus = &status
	}
	return &out, nil
}

func (g grokHerdr) PaneSendText(paneID, text string) error {
	return g.pane.PaneSendText(g.ctx, paneID, text)
}

func (g grokHerdr) PaneSendKeys(paneID string, keys []string) error {
	return g.pane.PaneSendKeys(g.ctx, paneID, keys)
}

func (g grokHerdr) PaneRead(paneID, source string, lines uint32) (herdr.PaneRead, error) {
	text, err := g.pane.PaneRead(g.ctx, paneID, source, lines)
	return herdr.PaneRead{Text: text}, err
}
