package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostherdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/hostloops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrintegration"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrmaint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrupgrade"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

type hostHerdrWiring struct {
	upgrade     *herdrupgrade.Service
	integration *herdrintegration.Service
}

func wireHostHerdr(c *core) error {
	w, auth := &c.hostHerdr, c.hosts.auth
	emit := func(ctx context.Context, kind string, payload any) error { return c.bus.Emit(ctx, kind, payload) }
	var err error
	w.integration, err = herdrintegration.New(herdrintegration.Deps{
		Hosts: c.mgrHosts(), Tools: c.hosts.tools, Ops: herdrintegration.RealOps{Auth: auth, Exec: c.rt.HostExec}, Emit: emit, Clock: c.rt.Clock,
	})
	if err != nil {
		return err
	}
	c.loops = append(c.loops, loop{name: herdrintegration.LoopName, run: w.integration.Run})
	w.upgrade, err = herdrupgrade.New(herdrupgrade.Deps{
		Store: c.store, Registry: c.hostUp.registry, Windows: upgradeWindows{c.maint.svc}, Hosts: upgradeHosts{c},
		Upstream: c.hostUp.watch, Bots: upgradeBots{c}, Ping: herdrupgrade.ClientPinger{Client: c.hosts.conns.mgr.Client},
		OpsFor: func(ctx context.Context, host string) (herdrupgrade.Ops, bool) {
			instance, _ := c.shareInstance()
			return herdrupgrade.RealOps{Auth: auth, Exec: c.rt.HostExec, DataDir: c.rt.RuntimeMeta.DataDir(), Instance: instance}.For(ctx, host)
		},
		RefreshVersion: c.refreshHerdrVersion, Emit: emit, Tasks: c.rt.BgTasks, Clock: c.rt.Clock, DataDir: c.rt.RuntimeMeta.DataDir(), Files: c.rt.LocalFS,
	})
	if err != nil {
		return err
	}
	hostherdr.Configure(hostherdr.Runtime{Upgrade: w.upgrade, Integration: w.integration, UpgradeGaps: c.herdrUpgradeGaps})
	c.onShutdown = append(c.onShutdown, hostherdr.Reset)
	return nil
}

func (c *core) herdrUpgradeGaps() []string {
	gaps := append(c.maint.svc.Missing(), c.herdrNotifyGaps()...)
	gaps = append(gaps, c.restartGaps()...)
	if c.share.sources.instance == nil {
		gaps = append(gaps, "share instance")
	}
	return gaps
}

func (c *core) refreshHerdrVersion(ctx context.Context, host string) {
	fence, err := c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	versions := hostloops.MgrVersions{Mgr: c.hosts.conns.mgr, Exec: c.rt.HostExec, Cache: c.hosts.tools}
	versions.Refresh(ctx, host, *fence, versions.ProbeCLI(ctx, host, *fence))
}

type upgradeWindows struct{ svc *herdrmaint.Service }

func (w upgradeWindows) OpenAs(ctx context.Context, minutes int64, actor, reason string) (*herdrupgrade.Window, error) {
	win, err := w.svc.OpenAs(ctx, minutes, actor, reason)
	return (*herdrupgrade.Window)(win), err
}

func (w upgradeWindows) CloseAs(ctx context.Context, win herdrupgrade.Window, actor string, reason *string) ([]string, error) {
	return w.svc.CloseAs(ctx, herdrmaint.Window(win), actor, reason)
}

type upgradeHosts struct{ c *core }

func (h upgradeHosts) IsSharedHost(ctx context.Context, host string) bool {
	return hostEvents{h.c}.IsSharedHost(ctx, host)
}

func (h upgradeHosts) SessionForHost(host string) (string, bool) {
	return h.c.hosts.sessions.SessionForHost(host)
}

type upgradeBots struct{ c *core }

func (b upgradeBots) RestartBotResumeNative(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
	return b.c.lcRun.start.RestartBotWith(ctx, bot, ports.StartOpts{ResumeNative: true})
}

func (b upgradeBots) RelayToParent(ctx context.Context, parent ports.BotID, text, requestID string) error {
	from := responder.DaemonSender
	_, err := b.c.lcSend.send.Orchestrator.PromptRelayedQueueable(ctx, parent, text, requestID, &from, ports.QueueClassRelay)
	return err
}
