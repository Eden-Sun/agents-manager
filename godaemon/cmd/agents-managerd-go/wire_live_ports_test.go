package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func liveAssembly(t *testing.T) *core {
	t.Helper()
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(releaseRouteRuntimes)
	assemblyHome(t)
	c.rt = newRuntimeSet(c)
	closeMaintenanceOnCleanup(t, c)
	keepLiveHTTPOffline(c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
	return c
}

func assemblyHome(t *testing.T) {
	t.Helper()
	home, err := os.MkdirTemp("", "am-live-home-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	}
}

func TestLiveAssemblyHasNoReplayPorts(t *testing.T) {
	c := liveAssembly(t)
	if got := c.validatePorts(); !slices.Equal(got, []string{"live mode must not use shadow DB"}) {
		t.Fatalf("expected only the isolated database to prevent startup, got %v", got)
	}
	for name, p := range map[string]ports.ModeMarker{
		"http": c.outbound.http, "ssh": c.outbound.ssh, "push": c.outbound.push, "stdio": c.outbound.stdio,
	} {
		if p == nil || p.PortMode() != ports.ModeLive {
			t.Errorf("%s: expected a live port, got %T", name, p)
		}
	}
	live := []string{
		"core.liveHTTP", "hostexec.Port", "hostexec.SSH", "hostexec.Stdio", "webpush.HTTPSender",
		"herdrport.Port", "memproc.LivePaneProbe", "paneidentity.LiveProcEnv", "judge.LiveLLM",
		"deploynow.ExecGit", "deploynow.LiveActions", "main.liveHerdrRoutes",
	}
	slices.Sort(live)
	if got := effectsInWiring(c, live...); !slices.Equal(got, live) {
		t.Errorf("live adapters = %v, want %v", got, live)
	}
	if got := effectsInWiring(c,
		"main.denyPort", "main.shadowDeployActions", "main.shadowHerdrRoutes", "shadow.ReplayHerdr", "shadow.ReplayLLM",
		"main.shadowFS", "main.shadowClock", "main.shadowBotLock", "main.shadowBgTasks", "main.shadowDB",
	); len(got) != 0 {
		t.Errorf("live wiring selected replay ports: %v", got)
	}
	if err := c.outbound.guard("live assembly"); err != nil || c.deny.Calls() != 0 {
		t.Errorf("live assembly reached the refusal port: %v, calls=%d", err, c.deny.Calls())
	}
}

func TestLiveAssemblyUsesLocalHostGeneration(t *testing.T) {
	c := liveAssembly(t)
	ctx := t.Context()
	fence, err := c.hosts.auth.Fence(ctx, "local")
	if err != nil || fence == nil || fence.Generation == 0 {
		t.Fatalf("expected a live local fence, got %v (%v)", fence, err)
	}
	file := filepath.Join(t.TempDir(), "readback")
	if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := c.rt.HostExec.ReadFile(ctx, *fence, file, 64)
	if err != nil || string(got) != "fixture" {
		t.Fatalf("local read with the current fence returned %q (%v)", got, err)
	}
	stale := *fence
	stale.Generation++
	if _, err := c.rt.HostExec.ReadFile(ctx, stale, file, 64); err == nil {
		t.Fatal("a stale fence read the local file")
	}
}
