package sendwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type RecheckClient struct{ c *paneClient }

func (w *Wiring) RecheckClient(ctx context.Context, run db.Run) (*RecheckClient, error) {
	c, err := w.clientForRun(ctx, run)
	if err != nil {
		return nil, err
	}
	return &RecheckClient{c}, nil
}

func (r *RecheckClient) Target() (ports.HostFence, ports.SessionID) { return r.c.fence, r.c.session }

func (r *RecheckClient) PaneGet(ctx context.Context, pane string) (*herdr.PaneInfo, error) {
	p, err := r.c.herdr().PaneGet(ctx, r.c.fence, r.c.session, pane)
	if err != nil || p == nil {
		return nil, err
	}
	out := herdr.PaneInfo{PaneID: p.ID, WorkspaceID: p.WorkspaceID, TabID: p.TabID, Cwd: &p.Cwd, ForegroundCwd: p.ForegroundCwd, Agent: p.Agent}
	if p.AgentStatus != nil {
		status := herdr.AgentStatus(*p.AgentStatus)
		out.AgentStatus = &status
	}
	return &out, nil
}

func (r *RecheckClient) AgentGet(ctx context.Context, pane string) (*herdr.AgentInfo, error) {
	return r.c.AgentGet(ctx, pane)
}

func (r *RecheckClient) ReadStyledSnapshot(ctx context.Context, pane, source string, lines uint32) (herdr.PaneRead, error) {
	h := r.c.herdr()
	read, err := h.PaneReadANSI(ctx, r.c.fence, r.c.session, pane, ports.PaneReadSource(source), lines)
	if err != nil && composer.AnsiUnsupported(err) {
		read, err = h.PaneRead(ctx, r.c.fence, r.c.session, pane, ports.PaneReadSource(source), lines)
	}
	if err != nil {
		return herdr.PaneRead{}, err
	}
	return herdr.PaneRead{PaneID: read.PaneID, Source: read.Source, Format: read.Format, Text: read.Text, Revision: read.Revision, Truncated: read.Truncated}, nil
}

func (r *RecheckClient) FenceIsCurrentNow() bool { return r.c.Current(context.Background()) }
