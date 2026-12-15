package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	runnerswire "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func wireHostMuse(c *core) {
	if c.run.quotaStore == nil {
		return
	}
	auth := c.hosts.auth
	models := runaux.NewModels(runaux.ModelsDeps{
		Exec:  c.rt.HostExec,
		Hosts: runaux.AuthorityHostTable{Auth: auth, Hosts: auth, Entries: auth},
		Tools: runnerswire.Tools{View: c.hosts.tools, Config: c.configIdentities, Homes: auth},
	})
	q := &quotaRun{c: c}
	c.hostSvc.muse = &rq.MuseDeps{
		Disabled: c.run.kindPrefs.KindDisabled, Fence: auth.Fence, IsCurrent: currentHosts{c}.IsCurrent,
		Tools: c.hosts.tools, Detect: c.detectHostTools, CLI: models.MuseCLI, IdentityHome: models.IdentityHome,
		SetLoggedIn: func(ctx context.Context, host string, fence ports.HostFence, loggedIn bool) bool {
			return q.setToolLoggedIn(ctx, host, "muse", fence, loggedIn)
		},
		RecordIdentityLogin: func(ctx context.Context, host, name string, fence ports.HostFence, loggedIn bool) bool {
			return q.recordIdentity(ctx, host, name, fence, &loggedIn, nil, nil)
		},
		EmitHostChanged: q.hostChanged,
		Identities: func(ctx context.Context, host string) []tools.Identity {
			list, _ := c.lcRun.launcher.Identities(ctx, host)
			return list
		},
		Base: func(host, kind string, identity *string) string {
			return quota.QuotaBaseForHost(c.run.peers.quotaIDs, host, kind, identity)
		},
		Clients: rq.HerdrProbeClients{Herdr: c.rt.HerdrPort, Sessions: &quotaRun{c: c}, Sockets: c.rt.HerdrPort},
		Marked:  rq.MarkedPane{Clock: c.rt.Clock, Probe: c.lcPoll.probes},
		Home:    auth.Home,
		Store:   c.run.quotaStore, Backoff: rq.NewBackoff(c.rt.Clock.Now),
	}
	muse := *c.hostSvc.muse
	c.loops = append(c.loops, loop{name: rq.MusePollerLoopName, restartable: true, run: func(ctx context.Context) {
		muse.Run(ctx, c.pollableHosts)
	}})
}

func (c *core) detectHostTools(ctx context.Context, host string) error {
	fence, err := c.hosts.auth.Fence(ctx, host)
	if err != nil {
		return err
	}
	if fence == nil {
		return ports.NewPortError(ports.PortNotFound, "host `"+host+"` is not configured")
	}
	_, err = c.hostSvc.baseline.DetectTools(ctx, host, *fence)
	return err
}
