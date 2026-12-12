package main

import (
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestLiveAssemblyHasNoReplayPorts(t *testing.T) {
	opts := shadowOptions(t)
	opts.mode = ports.ModeLive
	c, err := newShadowCore(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.closeShadowResources)
	t.Cleanup(releaseRouteRuntimes)
	t.Setenv("HOME", t.TempDir())
	c.rt = newRuntimeSet(c)
	if err := c.wireDomains(); err != nil {
		t.Fatal(err)
	}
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
