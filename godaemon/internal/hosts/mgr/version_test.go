//go:build unix

package mgr

import (
	"context"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type cliCache map[string]*string

func (c cliCache) HerdrCLI(host string) *string { return c[host] }

func (c cliCache) SetHerdrCLI(host string, cli *string, current func() bool) bool {
	if !current() {
		return false
	}
	if _, ok := c[host]; ok {
		c[host] = cli
	}
	return true
}

func str(s string) *string { return &s }

func TestHandoffUpdatesTheCachedServerVersionAndPushesHostChanged(t *testing.T) {
	m, rec := newTestManager(t, false, serveLocalPing(t))
	if _, err := m.Client(hosts.LocalHost).Ping(); err != nil {
		t.Fatal(err)
	}
	fence, err := m.Authority().Fence(context.Background(), hosts.LocalHost)
	if err != nil || fence == nil {
		t.Fatalf("local fence: %v", err)
	}
	cache := cliCache{hosts.LocalHost: str("herdr 0.8.2")}
	if !m.RefreshVersion(context.Background(), hosts.LocalHost, *fence, str("herdr 0.9.1"), cache) {
		t.Fatal("a changed CLI version must report a change")
	}
	if got := cache[hosts.LocalHost]; got == nil || *got != "herdr 0.9.1" {
		t.Fatalf("cached CLI version %v", got)
	}
	v := m.VersionSummary(hosts.LocalHost, true, cache[hosts.LocalHost])
	if v.ServerVersion == nil || *v.ServerVersion != "0.9.1" || v.Protocol == nil || *v.Protocol != 22 {
		t.Fatalf("server %+v", v)
	}
	if rec.count(func(r *recorder) int { return r.changed }) == 0 {
		t.Fatal("a version change must push host_changed")
	}
}

func TestUnreadableCLIOrServerBecomesNullNotStale(t *testing.T) {
	sock := serveLocalPing(t)
	m, _ := newTestManager(t, false, sock)
	if _, err := m.Client(hosts.LocalHost).Ping(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sock); err != nil {
		t.Fatal(err)
	}
	fence, err := m.Authority().Fence(context.Background(), hosts.LocalHost)
	if err != nil || fence == nil {
		t.Fatalf("local fence: %v", err)
	}
	cache := cliCache{hosts.LocalHost: str("herdr 0.9.1")}
	m.RefreshVersion(context.Background(), hosts.LocalHost, *fence, nil, cache)
	if cache[hosts.LocalHost] != nil {
		t.Fatal("an unreadable CLI version must not keep the old value")
	}
	v := m.VersionSummary(hosts.LocalHost, true, cache[hosts.LocalHost])
	if v.ServerVersion != nil || v.CLIVersion != nil {
		t.Fatalf("unknown must be null, got %+v", v)
	}
}

func TestACLIVersionMeasuredBeforeAReconfigureIsNotAttachedToTheNewHost(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	m.Apply([]hosts.HostCfg{gpuCfg()})
	old, err := m.Authority().Fence(context.Background(), "gpu")
	if err != nil || old == nil {
		t.Fatalf("fence: %v", err)
	}
	moved := gpuCfg()
	moved.SSH = "gpu-b.invalid"
	m.Apply([]hosts.HostCfg{moved})
	var fence ports.HostFence = *old
	cache := cliCache{"gpu": str("herdr 0.9.1")}
	if m.RefreshVersion(context.Background(), "gpu", fence, str("herdr 0.8.2"), cache) {
		t.Fatal("a superseded probe must not report a change")
	}
	if got := cache["gpu"]; got == nil || *got != "herdr 0.9.1" {
		t.Fatalf("the new host's cache was overwritten: %v", got)
	}
}

func TestRefreshVersionNeverCreatesAToolEntry(t *testing.T) {
	m, _ := newTestManager(t, false, serveLocalPing(t))
	if _, err := m.Client(hosts.LocalHost).Ping(); err != nil {
		t.Fatal(err)
	}
	fence, err := m.Authority().Fence(context.Background(), hosts.LocalHost)
	if err != nil || fence == nil {
		t.Fatalf("local fence: %v", err)
	}
	cache := cliCache{}
	m.RefreshVersion(context.Background(), hosts.LocalHost, *fence, str("herdr 0.9.1"), cache)
	if _, ok := cache[hosts.LocalHost]; ok {
		t.Fatal("a host without a detected tools entry must not get one from a version probe")
	}
}
