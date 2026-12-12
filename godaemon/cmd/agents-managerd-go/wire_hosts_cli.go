package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostchain"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostlogin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/hostloops"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/agyinstall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrupgrade"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitylogin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/updatechain"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/updatewatch"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	herdrUpdateResource = "herdr_update"
	herdrGateSecs       = 30
)

type hostUpdatesWiring struct {
	registry *herdrupgrade.Registry
	watch    *upstreamupdate.Watch
	disk     *updatewatch.DiskVersions
	runner   *cliupdate.Real
	updates  *cliupdate.Service
	agy      *agyinstall.Service
	chain    *updatechain.Service
	prelogin *identitylogin.Prelogin
}

func wireHostUpdates(c *core) error {
	w := &c.hostUp
	w.registry = herdrupgrade.NewRegistry()
	c.rt.Maintenance = herdrSendGate{MaintenancePort: c.rt.Maintenance, registry: w.registry}
	c.maint.in.UpgradeRunning = w.registry.IsRunning
	w.watch = &upstreamupdate.Watch{}
	w.disk = &updatewatch.DiskVersions{
		Fence: func(ctx context.Context, host string) (ports.HostFence, bool) {
			return c.events.in.HostFence(ctx, host)
		},
		IsCurrent: c.hostIsCurrent,
		Probe:     c.installedVersion,
	}
	auth, bulk := c.hosts.auth, c.hostSvc.bulk
	var err error
	if w.runner, err = cliupdate.NewReal(c.rt.HostExec, auth, c.mgrHosts().Connected, bulk); err != nil {
		return err
	}
	w.updates, err = cliupdate.New(c.lifetime(), cliupdate.Deps{
		Store: c.store, DataDir: c.rt.RuntimeMeta.DataDir(), Files: c.rt.LocalFS, Hosts: auth, Events: c.bus,
		EmitBotStatus: botStatusEmitter{c}.EmitBotStatus, Upstream: w.watch, NoteInstalled: c.noteInstalled,
		ForgetDiskVersion: w.disk.Forget, HerdrUpgrading: w.registry.IsRunning, MuseVersion: c.museRunningVersion, KindDisabled: c.run.kindPrefs.KindDisabled,
	})
	if err != nil {
		return err
	}
	env, err := agyinstall.NewReal(c.rt.HostExec, auth, c.outbound.http)
	if err != nil {
		return err
	}
	w.agy, err = agyinstall.New(agyinstall.Deps{
		Env: env, Hosts: auth, Connected: c.mgrHosts().Connected, Tools: c.hosts.tools, Detector: c.hostSvc.baseline, KindDisabled: c.run.kindPrefs.KindDisabled,
	})
	if err != nil {
		return err
	}
	w.chain, err = updatechain.New(c.lifetime(), updatechain.Deps{
		Store: c.store, Updates: w.updates, Runner: w.runner, Hosts: auth, Bulk: bulk, Events: c.bus,
		ScheduleIDs: func(ctx context.Context, ids []string) error { return cclass.ScheduleIDs(ctx, c.hosts.cclass, ids) },
	})
	if err != nil {
		return err
	}
	w.prelogin, err = identitylogin.NewPrelogin(identitylogin.PreloginDeps{
		InUse:         upstreamupdate.Live{Store: c.store, Tools: c.hosts.tools.Snapshot}.InUse,
		Snapshot:      w.watch.Snapshot,
		Install:       loginInstaller{c}.install,
		NoteInstalled: c.noteInstalled,
		Lifetime:      c.lifetime(),
	})
	if err != nil {
		return err
	}

	c.events.in.CLIUpdate = c.startCLIUpdate
	c.events.in.AgyInstall = w.agy.AgyInstall
	c.events.in.AgyLatest = w.agy.Latest
	c.api.state.CLIUpdates = func(ctx context.Context) any { return w.updates.RunningList(ctx) }
	c.api.state.UpdateChains = func(ctx context.Context) any { return w.chain.RunningList(ctx) }
	c.api.state.HerdrUpdates = func(context.Context) any { return w.registry.RunningList() }

	c.hostSvc.login.Prelogin = w.prelogin
	hostlogin.Configure(c.hostSvc.login)
	if err := hostupdate.Configure(hostupdate.Runtime{
		Updates: w.updates, Runner: w.runner, ClearAttempt: c.updateAttempts().Clear, Gaps: c.restartGaps,
	}); err != nil {
		return err
	}
	if err := hostchain.Configure(hostchain.Runtime{
		Agy: w.agy, Chains: w.chain, Bulk: bulk, ClearAttempt: c.updateAttempts().Clear, NoteInstalled: c.noteInstalled, RestartGaps: c.restartGaps,
	}); err != nil {
		return err
	}
	wireHostUpdateRecovery(c)
	c.onShutdown = append(c.onShutdown, w.updates.Close, w.chain.Close, hostupdate.Reset, hostchain.Reset)
	return nil
}

func (c *core) mgrHosts() hostloops.MgrHosts {
	return hostloops.MgrHosts{Mgr: c.hosts.conns.mgr, Auth: c.hosts.auth, Local: c.hosts.conns.hooks.LocalHerdrConnected}
}

func (c *core) updateAttempts() upstreamupdate.Attempts {
	return upstreamupdate.Attempts{FS: c.rt.LocalFS, Path: upstreamupdate.AttemptsPath(c.rt.RuntimeMeta.DataDir())}
}

func (c *core) noteInstalled(ctx context.Context, kind, host, version string) {
	c.hostUp.watch.NoteInstalled(ctx, c.emitUpstream, kind, host, version)
}

func (c *core) restartGaps() []string {
	gaps := c.herdrResumeGaps()
	if c.lcRun.peers != nil && c.lcRun.peers.RefreshBackgroundJobs == nil {
		gaps = append(gaps, "peers.RefreshBackgroundJobs")
	}
	return gaps
}

type herdrSendGate struct {
	ports.MaintenancePort
	registry *herdrupgrade.Registry
}

func (g herdrSendGate) WindowHeld(ctx context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	if p, held := g.registry.Gate(); held {
		return &ports.WindowHeld{Resource: herdrUpdateResource, Owner: p.UpdateID, ExpiresAt: db.IsoIn(herdrGateSecs)}, nil, nil
	}
	return g.MaintenancePort.WindowHeld(ctx)
}

func isConflict(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcConflict
}

func (c *core) startCLIUpdate(ctx context.Context, host, kind, target string) (string, error) {
	got, err := c.hostUp.updates.Start(ctx, http.Header{}, host, &kind, &target, c.hostUp.runner)
	switch {
	case err == nil:
		id, _ := got["update_id"].(string)
		return id, nil
	case isConflict(err):
		return "", upstreamupdate.ErrInstallBusy
	}
	return "", errors.New(controller.LcDebug(err))
}

func (c *core) grokUpdate(ctx context.Context, host string) error {
	fence, err := c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return errors.New("主機不存在或連線中斷")
	}
	return c.grokUpdateAt(ctx, *fence)
}

func (c *core) grokUpdateAt(ctx context.Context, fence ports.HostFence) error {
	if fence.HostID == hosts.LocalHost {
		return upstreamupdate.GrokExec{Exec: func(ctx context.Context, fence ports.HostFence, script string) (ports.ExecResult, error) {
			return c.rt.HostExec.Exec(ports.WithExecBudget(ctx, upstreamupdate.GrokTimeout), fence, script, nil)
		}}.Update(ctx, fence, true)
	}
	_, err := cliupdate.RemoteSh(ctx, c.rt.HostExec, c.hosts.auth, fence, "grok update", upstreamupdate.GrokTimeout)
	return err
}

func (c *core) detectVersion(ctx context.Context, host, kind string) (string, bool) {
	fence, err := c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return "", false
	}
	return c.detectVersionAt(ctx, *fence, kind)
}

func (c *core) detectVersionAt(ctx context.Context, fence ports.HostFence, kind string) (string, bool) {
	ht, err := c.hostSvc.baseline.DetectTools(ctx, fence.HostID, fence)
	if err != nil || ht.Tools[kind].Version == nil {
		return "", false
	}
	return *ht.Tools[kind].Version, true
}
