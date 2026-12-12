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

func init() {
	allowedNil["hostSvc.muse"] = "misc（#2564 M10）：c.run.quotaStore 還沒建；建好後 wireHostMuse 會建 MuseDeps 並登錄 quota-muse-poller"
}

func wireHostMuse(c *core) {
	if c.run.quotaStore == nil {
		return
	}
	auth := c.hosts.auth
	models := runaux.NewModels(runaux.ModelsDeps{
		Exec:  c.rt.HostExec,
		Hosts: runaux.AuthorityHostTable{Auth: auth, Hosts: auth},
		Tools: runnerswire.Tools{View: c.hosts.tools, Config: c.configIdentities, Homes: auth},
	})
	c.hostSvc.muse = &rq.MuseDeps{
		Disabled: c.run.kindPrefs.KindDisabled, Fence: auth.Fence, IsCurrent: currentHosts{c}.IsCurrent,
		Tools: c.hosts.tools, Detect: c.detectHostTools, CLI: models.MuseCLI, IdentityHome: models.IdentityHome,
		Identities: func(ctx context.Context, host string) []tools.Identity {
			list, _ := c.lcRun.launcher.Identities(ctx, host)
			return list
		},
		Base: func(host, kind string, identity *string) string {
			return quota.QuotaBaseForHost(c.run.peers.quotaIDs, host, kind, identity)
		},
		Store: c.run.quotaStore, Backoff: rq.NewBackoff(c.rt.Clock.Now),
	}
	muse := *c.hostSvc.muse
	c.loops = append(c.loops, loop{name: rq.MusePollerLoopName, restartable: true, run: func(ctx context.Context) {
		muse.Run(ctx, c.pollableHosts)
	}})
}

func (c *core) configIdentities() []tools.Identity {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		return nil
	}
	return cfg.Identities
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

func (c *core) pollableHosts(context.Context) []string {
	var all []quota.HostInfo
	for _, name := range c.hosts.auth.Names() {
		st, _ := c.hosts.link.StatusOf(name)
		all = append(all, quota.HostInfo{Name: name, IsLocal: name == quota.LocalHost, Connected: st.Connected})
	}
	return quota.PollableHosts(all)
}
