package main

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type grokProbePane struct {
	ctx  context.Context
	pane rq.HerdrProbePane
}

var _ rq.ProbeHerdr = grokProbePane{}

func grokProbeClient(ctx context.Context, clients rq.HerdrProbeClients, fence ports.HostFence) (rq.ProbeClient, error) {
	got, err := clients.ClientForFence(ctx, fence.HostID, fence)
	if err != nil {
		return rq.ProbeClient{}, err
	}
	pane, ok := got.(rq.HerdrProbePane)
	if !ok {
		return rq.ProbeClient{}, fmt.Errorf("unexpected probe pane %T", got)
	}
	return rq.ProbeClient{Herdr: grokProbePane{ctx: ctx, pane: pane}, Socket: pane.Socket()}, nil
}

func grokPaneInfo(p ports.HerdrPaneInfo) herdr.PaneInfo {
	out := herdr.PaneInfo{PaneID: p.ID, WorkspaceID: p.WorkspaceID, TabID: p.TabID, Agent: p.Agent}
	if p.AgentStatus != nil {
		status := herdr.AgentStatus(*p.AgentStatus)
		out.AgentStatus = &status
	}
	return out
}

func (g grokProbePane) WorkspaceCreate(cwd, label string, env any) (herdr.WorkspaceInfo, herdr.PaneInfo, error) {
	vars, ok := env.(map[string]string)
	if !ok {
		return herdr.WorkspaceInfo{}, herdr.PaneInfo{}, fmt.Errorf("unexpected probe env %T", env)
	}
	ws, pane, err := g.pane.Herdr.WorkspaceCreate(g.ctx, g.pane.Fence, g.pane.Session, cwd, label, vars)
	return herdr.WorkspaceInfo{WorkspaceID: ws.ID}, grokPaneInfo(pane), err
}

func (g grokProbePane) WorkspaceClose(workspaceID string) error {
	return g.pane.WorkspaceClose(context.WithoutCancel(g.ctx), workspaceID)
}

func (g grokProbePane) AgentStart(name, kind, paneID string, args []string, timeoutMS uint64) (herdr.AgentInfo, error) {
	a, err := g.pane.Herdr.AgentStart(g.ctx, g.pane.Fence, g.pane.Session, name, kind, paneID, args, timeoutMS)
	return herdr.AgentInfo{Name: &a.Name, Agent: &a.Kind, PaneID: a.PaneID, WorkspaceID: a.WorkspaceID, TabID: a.TabID, AgentStatus: herdr.AgentStatus(a.Status)}, err
}

func (g grokProbePane) PaneGet(paneID string) (*herdr.PaneInfo, error) {
	p, err := g.pane.Herdr.PaneGet(g.ctx, g.pane.Fence, g.pane.Session, paneID)
	if err != nil || p == nil {
		return nil, err
	}
	info := grokPaneInfo(*p)
	return &info, nil
}

func (g grokProbePane) PaneSendText(paneID, text string) error {
	return g.pane.PaneSendText(g.ctx, paneID, text)
}

func (g grokProbePane) PaneSendKeys(paneID string, keys []string) error {
	return g.pane.PaneSendKeys(g.ctx, paneID, keys)
}

func (g grokProbePane) PaneRead(paneID, source string, lines uint32) (herdr.PaneRead, error) {
	text, err := g.pane.PaneRead(g.ctx, paneID, source, lines)
	return herdr.PaneRead{PaneID: paneID, Source: source, Text: text}, err
}
