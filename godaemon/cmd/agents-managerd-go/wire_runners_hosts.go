package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type runnerSessions struct{ c *core }

func (s runnerSessions) SessionForHost(_ context.Context, host ports.HostID) (ports.SessionID, bool) {
	return s.c.hosts.sessions.SessionForHost(host)
}

func (s runnerSessions) IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error) {
	return s.c.rt.HostRuntime.IsConnected(ctx, fence, session)
}

func (c *core) runnerHosts() runwire.Hosts {
	return runwire.Hosts{Auth: c.hosts.auth, Sessions: runnerSessions{c}, Instance: func() (string, bool) {
		return c.lcRun.run.Base.Instance, c.rt.RuntimeMeta.Isolated()
	}}
}

func (c *core) pollableHosts(context.Context) []string {
	links, err := c.hosts.sessions.Links()
	if err != nil {
		slog.Warn("host links unreadable; this round polls no host", "error", err)
		return nil
	}
	var out []string
	for _, l := range links {
		if l.Name == hosts.LocalHost || l.Connected {
			out = append(out, l.Name)
		}
	}
	return out
}

func (c *core) connectedHosts(context.Context) []string {
	links, err := c.hosts.sessions.Links()
	if err != nil {
		slog.Warn("host links unreadable", "error", err)
		return nil
	}
	var out []string
	for _, l := range links {
		if l.Connected {
			out = append(out, l.Name)
		}
	}
	return out
}

func (c *core) configIdentities() []tools.Identity {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("identities unreadable", "error", err)
		return nil
	}
	return cfg.Identities
}

func (c *core) runnerTools() runwire.Tools {
	return runwire.Tools{View: c.hosts.tools, Config: c.configIdentities, Homes: c.hosts.auth}
}

func (c *core) sharedHost(host string) (bool, error) {
	if host == hosts.LocalHost {
		return false, nil
	}
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		return false, err
	}
	return hosts.FlaggedIn(hostwire.HostCfgs(cfg.Hosts), host), nil
}

func (c *core) runnerEmit(ctx context.Context, kind string, payload any) {
	if err := c.bus.Emit(ctx, kind, payload); err != nil && ctx.Err() == nil {
		slog.Warn("runner event not emitted", "kind", kind, "error", err)
	}
}

type runnerSpawner struct{ c *core }

func (s runnerSpawner) SpawnNamed(name string, run func(context.Context)) {
	s.c.state.Background.Go(s.c.lifetime(), name, run)
}
