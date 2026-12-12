package main

import (
	"context"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostlogin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitylogin"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/toolinstall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

func wireHostLogins(c *core) error {
	w := &c.hostSvc
	logins, err := identitylogin.New(identitylogin.Deps{
		Hosts: c.hosts.auth, Shells: w.shells, Clients: w.clients, Herdr: c.rt.HerdrPort, Assist: w.assist,
		Tools: c.hosts.recheck.Deps, Recheck: c.hosts.recheck, Prompts: c.lcTurn.logins,
		HostChanged: c.hosts.changes.HostChanged, Detect: c.hosts.conns.loops.Detect, Lifetime: c.lifetime(),
		Muse: muse.Shadow{Exec: c.rt.HostExec},
	})
	if err != nil {
		return err
	}
	w.logins = logins
	w.installer, err = toolinstall.New(toolinstall.Deps{
		Hosts: c.hosts.auth, Shells: w.shells, Herdr: c.rt.HerdrPort, Detect: w.baseline.DetectTools,
		HostChanged: c.hosts.changes.HostChanged, Store: c.store, Prompts: c.lcSend.send.Orchestrator, Lifetime: c.lifetime(),
		Emit: func(ctx context.Context, kind string, payload map[string]any) { c.hostEmit(ctx, kind, payload) },
	})
	if err != nil {
		return err
	}
	rt := hostlogin.Runtime{Identities: logins, Installer: w.installer}
	if w.agy = c.run.agy; w.agy != nil {
		rt.AgyLogout = rq.AgyLogout{
			Deps:  *w.agy,
			Token: rq.NewAgyTokenProbe(c.rt.HostExec, c.rt.LocalFS, agyTokenHosts{c}),
			Emit:  func(ctx context.Context, kind string, payload map[string]any) { c.hostEmit(ctx, kind, payload) },
		}
	}
	w.login = rt
	hostlogin.Configure(rt)
	return nil
}

func (c *core) identityLoggedIn(ctx context.Context, host, identity string, _ ports.HostFence) {
	if agy := c.hostSvc.agy; agy != nil && agy.Probes != nil {
		agy.OnIdentityLoggedIn(ctx, host, identity)
	}
}

type agyTokenHosts struct{ c *core }

func (h agyTokenHosts) Connected(_ context.Context, fence ports.HostFence) bool {
	return fence.HostID == hosts.LocalHost || h.c.hosts.authority.ConnectedAt(fence)
}

func (agyTokenHosts) LocalHome() (string, bool) {
	home, err := os.UserHomeDir()
	return home, err == nil && home != ""
}

func (c *core) webPush() *webpush.Service {
	if c.schedules.peers.Push == nil {
		return nil
	}
	svc, mode := c.schedules.peers.Push()
	if mode != c.rt.Mode {
		return nil
	}
	return svc
}
