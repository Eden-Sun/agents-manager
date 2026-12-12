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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

func wireHostLogins(c *core) error {
	w := &c.hostSvc
	w.locks = rq.NewHostProbeLocks()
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
	if wireHostAgy(c); w.agy != nil {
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

func wireHostAgy(c *core) {
	quotas := c.run.quotaStore
	if quotas == nil {
		return
	}
	w, auth, cache := &c.hostSvc, c.hosts.auth, c.hosts.tools
	w.agy = &rq.AgyDeps{
		Fence: auth.Fence, IsCurrent: currentHosts{c}.IsCurrent, RunIfCurrent: auth.RunIfCurrent, Home: auth.Home,
		Tools: cache, Store: quotas, Errors: w.agyErrors, Locks: w.locks, Now: c.rt.Clock.Now,
		Backoff: rq.NewFencedCooldowns(c.rt.Clock.Now), AuthDenied: rq.NewFencedCooldowns(c.rt.Clock.Now),
		EmitHostChanged: c.hosts.changes.HostChanged,
		Detect: func(ctx context.Context, host string) error {
			fence, err := auth.Fence(ctx, host)
			if err != nil {
				return err
			}
			if fence == nil {
				return ports.NewPortError(ports.PortNotFound, "host `"+host+"` is not configured")
			}
			_, err = w.baseline.DetectTools(ctx, host, *fence)
			return err
		},
		Identities: func(ctx context.Context, host string) []tools.Identity {
			list, _ := c.lcRun.launcher.Identities(ctx, host)
			return list
		},
		KindDisabled: func(ctx context.Context, host string) bool { return c.run.kindPrefs.KindDisabled(ctx, host, "agy") },
		DisabledIdentities: func(ctx context.Context, host string) []string {
			var off []string
			list, _ := c.lcRun.launcher.Identities(ctx, host)
			for _, idn := range list {
				if idn.Kind == "agy" && c.run.kindPrefs.IdentityDisabled(ctx, host, "agy", idn.Name) {
					off = append(off, idn.Name)
				}
			}
			return off
		},
		SetLoggedInQuiet: func(ctx context.Context, host string, fence ports.HostFence, loggedIn bool) bool {
			changed := cache.SetLoggedIn(ctx, auth, fence, host, "agy", loggedIn)
			if changed && loggedIn {
				turnSlots{c}.ClearAuthPush(host, "agy", "")
			}
			return changed
		},
		RecordIdentityLogin: func(ctx context.Context, host, name string, fence ports.HostFence, loggedIn bool) bool {
			login := c.hosts.recheck.Deps.RecordIdentityLogin(ctx, host, name, fence, &loggedIn, nil, nil)
			if login.BecameLoggedIn {
				c.lcTurn.loginNeed.Clear(host, name)
			}
			return login.Changed
		},
	}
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
