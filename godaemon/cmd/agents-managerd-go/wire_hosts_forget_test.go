package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestIsSharedHostReadsTheConfigFlagLikeRustIsShared(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Hosts = append(cfg.Hosts, config.HostCfg{Name: "shared", SSH: "u@shared", SSHPort: 22, HerdrSession: "am-shared", SharedSession: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"shared": true, "gpu": false, hosts.LocalHost: false, "nope": false} {
		if got := (hostEvents{c}).IsSharedHost(ctx, host); got != want {
			t.Errorf("IsSharedHost(%q) = %v, want %v", host, got, want)
		}
		if got := c.hosts.conns.hooks.IsSharedHost(ctx, host); got != want {
			t.Errorf("mgr hooks IsSharedHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func gpuFence(t *testing.T, c *core) ports.HostFence {
	t.Helper()
	fence, err := c.hosts.auth.CurrentFence(context.Background(), "gpu")
	if err != nil || fence == nil {
		t.Fatalf("gpu fence: %v %v", fence, err)
	}
	return *fence
}

func publishOldMachineTools(t *testing.T, c *core) {
	t.Helper()
	cli := "herdr-old-9.9"
	ht := tools.HostTools{CheckedAt: "t1", HerdrCLI: &cli,
		Tools:      map[string]tools.ToolInfo{"claude": {Installed: true}},
		Identities: map[string]tools.IdentityInfo{"cc-old": {Name: "cc-old", Kind: "claude"}}}
	fence, err := c.hosts.auth.Fence(context.Background(), "gpu")
	if err != nil || fence == nil {
		t.Fatalf("gpu publish fence: %v %v", fence, err)
	}
	if !c.hosts.tools.Publish(context.Background(), c.hosts.auth, "gpu", ht, *fence) {
		t.Fatal("publish gpu tools")
	}
}

func lastHostChanged(t *testing.T, c *core, host string) string {
	t.Helper()
	backlog, _ := c.bus.Backlog(0)
	last := ""
	for _, ev := range backlog {
		var payload map[string]any
		if ev.Kind == eventbus.KindHostChanged && json.Unmarshal(ev.Data(), &payload) == nil && payload["name"] == host {
			last = string(ev.Data())
		}
	}
	return last
}

func TestForgettingAHostDropsW6ToolsSoARepointedHostDoesNotInheritThem(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	runRecovery(t, c)
	publishOldMachineTools(t, c)
	c.hosts.conns.mgr.Apply([]hosts.HostCfg{{Name: "gpu", SSH: "u@gpu2", HerdrSession: "am-gpu"}})
	if _, ok := c.hosts.tools.Snapshot("gpu"); ok {
		t.Fatal("re-pointing gpu must forget the old machine's detection like Rust forget_host_observations")
	}
	hostEvents{c}.HostChanged(ctx, gpuFence(t, c))
	got := lastHostChanged(t, c, "gpu")
	if got == "" || strings.Contains(got, "cc-old") || strings.Contains(got, "herdr-old-9.9") || strings.Contains(got, `"tools"`) {
		t.Fatalf("host_changed after re-pointing carries the old machine: %s", got)
	}
	publishOldMachineTools(t, c)
	c.hosts.conns.mgr.Apply(nil)
	if _, ok := c.hosts.tools.Snapshot("gpu"); ok {
		t.Fatal("removing gpu must forget its detection")
	}
}

type fixedConns map[string]mgr.Status

func (f fixedConns) StatusOf(name string) (mgr.Status, bool) {
	st, ok := f[name]
	return st, ok
}

func TestRemoteLinkStatusIsMainsMgrAndFeedsHostLinksAndAuthorityAlike(t *testing.T) {
	c := hostsCore(t)
	ctx := context.Background()
	runRecovery(t, c)
	want, ok := c.hosts.conns.mgr.StatusOf("gpu")
	got, gotOK := c.hosts.link.StatusOf("gpu")
	if !ok || !gotOK || got != want || got.Error != mgr.ReplayError {
		t.Fatalf("a remote's link status must be mgr's replay status: got %+v %v, mgr %+v %v", got, gotOK, want, ok)
	}
	fence := gpuFence(t, c)
	if c.hosts.authority.ConnectedAt(fence) {
		t.Fatal("a replay remote is not connected for the authority either")
	}
	c.hosts.link.Remote = fixedConns{"gpu": {Connected: true}}
	links, err := c.hostLinks(ctx)
	if err != nil || len(links) != 2 || links[1].Name != "gpu" || !links[1].Connected {
		t.Fatalf("hostLinks must read the remote through the same link: %v %v", links, err)
	}
	if !c.hosts.authority.ConnectedAt(fence) {
		t.Fatal("authority.ConnectedAt must read the remote through the same link as hostLinks")
	}
}

func TestShadowHostauthExecIsTheRefusingPort(t *testing.T) {
	c := hostsCore(t)
	runRecovery(t, c)
	before := c.deny.CallsFor("host exec")
	if _, err := c.hosts.auth.Home(context.Background(), gpuFence(t, c)); err == nil {
		t.Fatal("probing a remote HOME in shadow must fail")
	}
	if c.deny.CallsFor("host exec") <= before {
		t.Fatal("hostauth's exec must be the refusing port, so the probe is counted and refused")
	}
}
