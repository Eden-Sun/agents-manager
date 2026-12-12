package main

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestH22MissingHostLinksLeaveNoQuotaOrPurgeTargets(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	ctx := context.Background()
	c.hosts.link.Remote = fixedConns{"gpu": {Connected: true}}
	f := gpuFence(t, c)
	purge := purgeHosts{c}
	if !slices.Contains(c.run.probes.PollableHosts(ctx), "gpu") || !slices.Equal(purge.ConnectedRemoteHosts(ctx), []string{"gpu"}) {
		t.Fatal("connected control missing")
	}
	if session, err := c.run.probes.RemoteSession(ctx, "gpu", f); err != nil || session != "am-gpu" {
		t.Fatal(session, err)
	}
	connected := c.hosts.sessions.DefaultConnected
	c.hosts.sessions.DefaultConnected = nil
	defer func() { c.hosts.sessions.DefaultConnected = connected }()
	if links, err := c.hostLinks(ctx); err == nil || len(links) != 0 {
		t.Errorf("remote host guard: %v %v", links, err)
	}
	if got := c.run.probes.PollableHosts(ctx); len(got) != 0 {
		t.Errorf("quota: %v", got)
	}
	if got := purge.ConnectedRemoteHosts(ctx); len(got) != 0 {
		t.Errorf("purge: %v", got)
	}
	if session, err := c.run.probes.RemoteSession(ctx, "gpu", f); err == nil || session != "" {
		t.Errorf("remote session: %s %v", session, err)
	}
}

func TestH22ConfigUpdateAdoptsExternalHostAndIdentityForGuardsAndProbes(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	ctx := context.Background()
	shared := func() bool { return c.hosts.conns.hooks.IsSharedHost(ctx, "gpu") }
	if shared() || (purgeHosts{c}).IsSharedHost(ctx, "gpu") {
		t.Fatal("unexpected shared host")
	}
	path := c.hosts.cfg.Path()
	reload := func(raw string) error {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		return c.hosts.cfg.Update(ctx, func(*config.Config) error { return nil })
	}
	if err := reload(liveHostsConfig + `shared_session = true
[[identities]]
name = "sample"
kind = "claude"
host = "gpu"
[identities.env]
CLAUDE_CONFIG_DIR = "$HOME/.claude-sample"
`); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		if !shared() {
			t.Error("host guard missed external config")
		}
		if !(purgeHosts{c}).IsSharedHost(ctx, "gpu") {
			t.Error("purge missed external config")
		}
		id, err := c.hosts.identities.IdentityForHost(ctx, "gpu", "sample")
		if err != nil || id == nil || id.Host != "gpu" || id.Kind != "claude" {
			t.Errorf("identity: %+v %v", id, err)
		}
		ids := c.run.probes.identities(ctx, "gpu")
		if len(ids) != 2 || ids[0].Name != "sample" || ids[0].Host != "gpu" || ids[1].Name != tools.AgyDefaultIdentity {
			t.Errorf("quota identities: %+v", ids)
		}
	}
	check()
	if err := reload("[[hosts"); err == nil {
		t.Fatal("accepted broken config")
	}
	check()
	if err := reload(liveHostsConfig); err != nil {
		t.Fatal(err)
	}
	ids := c.run.probes.identities(ctx, "gpu")
	if shared() || (purgeHosts{c}).IsSharedHost(ctx, "gpu") || len(ids) != 1 || ids[0].Name != tools.AgyDefaultIdentity {
		t.Fatal("removed settings survived reload")
	}
}

func TestH22AConnectedReplacementCannotAuthorizeThePreviousQuotaProbe(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	ctx := context.Background()
	c.hosts.link.Remote = fixedConns{"gpu": {Connected: true}}
	previous := gpuFence(t, c)
	current, ok := c.hosts.auth.Reconnect("gpu")
	if !ok || current.SameAuthority(previous) || !c.hosts.authority.ConnectedAt(current) {
		t.Fatal("expected a connected replacement")
	}
	if c.hosts.authority.ConnectedAt(previous) {
		t.Error("old authority survived reconnect")
	}
	if session, err := c.run.probes.RemoteSession(ctx, "gpu", previous); err == nil || session != "" {
		t.Errorf("old probe received session %q: %v", session, err)
	}
	if session, err := c.run.probes.RemoteSession(ctx, "gpu", current); err != nil || session != "am-gpu" {
		t.Fatal(session, err)
	}
}
