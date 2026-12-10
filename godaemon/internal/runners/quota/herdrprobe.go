package quota

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HerdrProbePane struct {
	Herdr   ports.HerdrPort
	Fence   ports.HostFence
	Session ports.SessionID
}

var _ ProbePane = HerdrProbePane{}

func (p HerdrProbePane) Socket() string { return string(p.Fence.HostID) + "/" + string(p.Session) }

func (p HerdrProbePane) WorkspaceCreate(ctx context.Context, cwd, label string, env map[string]string) (string, string, error) {
	ws, pane, err := p.Herdr.WorkspaceCreate(ctx, p.Fence, p.Session, cwd, label, env)
	return ws.ID, pane.ID, err
}

func (p HerdrProbePane) WorkspaceList(ctx context.Context) ([]string, error) {
	list, err := p.Herdr.WorkspaceList(ctx, p.Fence, p.Session)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(list))
	for _, w := range list {
		ids = append(ids, w.ID)
	}
	return ids, nil
}

func (p HerdrProbePane) WorkspaceClose(ctx context.Context, workspaceID string) error {
	return p.Herdr.WorkspaceClose(ctx, p.Fence, p.Session, workspaceID)
}

func (p HerdrProbePane) PaneSendText(ctx context.Context, paneID, text string) error {
	return p.Herdr.PaneSendText(ctx, p.Fence, p.Session, paneID, text)
}

func (p HerdrProbePane) PaneSendKeys(ctx context.Context, paneID string, keys []string) error {
	return p.Herdr.PaneSendKeys(ctx, p.Fence, p.Session, paneID, keys)
}

func (p HerdrProbePane) PaneRead(ctx context.Context, paneID, source string, lines uint32) (string, error) {
	r, err := p.Herdr.PaneRead(ctx, p.Fence, p.Session, paneID, ports.PaneReadSource(source), lines)
	return r.Text, err
}

type RemoteProbeSessions interface {
	RemoteSession(ctx context.Context, host string, fence ports.HostFence) (ports.SessionID, error)
	ProbeTag(ctx context.Context, host string) (string, bool)
}

type HerdrProbeClients struct {
	Herdr    ports.HerdrPort
	Sessions RemoteProbeSessions
}

var _ ProbeClients = HerdrProbeClients{}

func (c HerdrProbeClients) PortMode() ports.Mode { return c.Herdr.PortMode() }

func (c HerdrProbeClients) ClientForFence(ctx context.Context, host string, fence ports.HostFence) (ProbePane, error) {
	var session ports.SessionID
	var err error
	if fence.HostID == hosts.LocalHost {
		session, err = c.Herdr.EnsureProbeSession(ctx, fence)
	} else {
		session, err = c.Sessions.RemoteSession(ctx, host, fence)
	}
	if err != nil {
		return nil, err
	}
	return HerdrProbePane{Herdr: c.Herdr, Fence: fence, Session: session}, nil
}

func (c HerdrProbeClients) ProbeTag(ctx context.Context, host string) (string, bool) {
	return c.Sessions.ProbeTag(ctx, host)
}
