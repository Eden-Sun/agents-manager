package runwire

import (
	"context"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type BotSessions interface {
	SessionForBot(ctx context.Context, bot ports.BotID, host ports.HostID) (*ports.SessionID, error)
}

type SpawnHerdrPort interface {
	PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error)
	AgentList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrAgentInfo, error)
}

type SpawnHosts struct {
	Auth     Authority
	Sessions BotSessions
	Herdr    SpawnHerdrPort
}

var _ relay.SpawnHosts = SpawnHosts{}
var _ relay.HerdrAgents = SpawnHosts{}

func (h SpawnHosts) Fence(ctx context.Context, host string) relay.SpawnFence {
	f, err := h.Auth.Fence(ctx, host)
	if err != nil || f == nil {
		return nil
	}
	return spawnFence{h: h, fence: *f}
}

func (h SpawnHosts) AgentList(ctx context.Context, host, session string) ([]relay.ChildAgent, bool, error) {
	f, err := h.Auth.Fence(ctx, host)
	if err != nil {
		return nil, false, err
	}
	if f == nil {
		return nil, false, nil
	}
	agents, err := spawnHerdr{h: h, fence: *f, session: session}.AgentList(ctx)
	if err != nil {
		return nil, false, err
	}
	current, err := h.Auth.IsCurrent(ctx, *f)
	return agents, err == nil && current, nil
}

type spawnFence struct {
	h     SpawnHosts
	fence ports.HostFence
}

func (f spawnFence) AuthorityKey() string {
	return f.fence.HostID + "\x00" + strconv.FormatUint(f.fence.Generation, 10)
}

func (f spawnFence) IsCurrentNow() bool {
	ok, err := f.h.Auth.IsCurrent(context.Background(), f.fence)
	return err == nil && ok
}

func (f spawnFence) RunCurrent(ctx context.Context, fn func(context.Context) error) (error, bool) {
	ran, err := f.h.Auth.RunIfCurrent(ctx, f.fence, fn)
	return err, ran
}

func (f spawnFence) SessionForBot(ctx context.Context, botID string) *string {
	if !f.IsCurrentNow() {
		return nil
	}
	session, err := f.h.Sessions.SessionForBot(ctx, botID, f.fence.HostID)
	if err != nil || session == nil {
		return nil
	}
	return session
}

func (f spawnFence) Herdr(_ context.Context, session string) relay.SpawnHerdr {
	if session == "" || !f.IsCurrentNow() {
		return nil
	}
	return spawnHerdr{h: f.h, fence: f.fence, session: session}
}

type spawnHerdr struct {
	h       SpawnHosts
	fence   ports.HostFence
	session string
}

func (c spawnHerdr) PaneGet(ctx context.Context, pane string) (*relay.PaneInfo, error) {
	p, err := c.h.Herdr.PaneGet(ctx, c.fence, c.session, pane)
	if err != nil || p == nil {
		return nil, err
	}
	out := relay.PaneInfo{Agent: p.Agent, ForegroundCwd: p.ForegroundCwd}
	if p.Cwd != "" {
		cwd := p.Cwd
		out.Cwd = &cwd
	}
	return &out, nil
}

func (c spawnHerdr) AgentList(ctx context.Context) ([]relay.ChildAgent, error) {
	agents, err := c.h.Herdr.AgentList(ctx, c.fence, c.session)
	if err != nil {
		return nil, err
	}
	out := make([]relay.ChildAgent, len(agents))
	for i, a := range agents {
		out[i] = relay.ChildAgent{PaneID: a.PaneID}
		if trimmedOrNil(a.TerminalID) != nil {
			out[i].TerminalID = a.TerminalID
		}
		if s := a.AgentSession; s != nil && (s.Kind == nil || *s.Kind == "id") {
			v := s.Value
			out[i].NativeSessionID = trimmedOrNil(&v)
		}
	}
	return out, nil
}

func trimmedOrNil(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return nil
	}
	return &v
}
