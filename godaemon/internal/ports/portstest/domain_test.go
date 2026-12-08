package portstest

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	_ ports.JudgeLLM           = (*FakeJudgeLLM)(nil)
	_ ports.MaintenancePort    = (*FakeMaintenancePort)(nil)
	_ ports.TurnCloseServices  = (*FakeTurnCloseServices)(nil)
	_ ports.TurnControl        = (*FakeTurnControl)(nil)
	_ ports.SupervisorTurnOps  = (*FakeSupervisorTurnOps)(nil)
	_ ports.SupervisorQuotaOps = (*FakeSupervisorQuotaOps)(nil)
	_ ports.JudgeOps           = (*FakeJudgeOps)(nil)
	_ ports.HostProbes         = (*FakeHostProbes)(nil)
	_ ports.LocalAccountView   = (*FakeLocalAccountView)(nil)
	_ ports.IncidentState      = (*FakeIncidentState)(nil)
	_ ports.BotLamp            = (*FakeBotLamp)(nil)
	_ ports.ControllerRuntime  = (*FakeControllerRuntime)(nil)
	_ ports.CandidateSwitch    = (*FakeCandidateSwitch)(nil)
	_ ports.DaemonConnection   = (*FakeDaemonConnection)(nil)
	_ ports.ConfigProjection   = (*FakeConfigProjection)(nil)
)

func TestRuntimeSetValidateGuardsModeTypedNilAndShadowDB(t *testing.T) {
	host := NewFakeHost(nil, "/tmp/am-fake", 1700000000000)
	rs := host.RuntimeSet()
	if err := rs.Validate(); err != nil {
		t.Fatalf("expected valid replay RuntimeSet, got %v", err)
	}

	rsLive := host.RuntimeSet()
	rsLive.Mode = ports.ModeLive
	if err := rsLive.Validate(); !errors.Is(err, &ports.PortError{Kind: ports.PortInvalidInput}) {
		t.Fatalf("expected ModeLive with fake ports to fail, got %v", err)
	}

	rsTypedNil := host.RuntimeSet()
	var nilClock *FakeClock
	rsTypedNil.Clock = nilClock
	if err := rsTypedNil.Validate(); !errors.Is(err, &ports.PortError{Kind: ports.PortInvalidInput}) {
		t.Fatalf("expected typed-nil Clock to fail, got %v", err)
	}

	rsNonShadow := host.RuntimeSet()
	rsNonShadow.DBContext = &FakeDBContext{shadow: false, mode: ports.ModeReplay}
	if err := rsNonShadow.Validate(); !errors.Is(err, &ports.PortError{Kind: ports.PortInvalidInput}) {
		t.Fatalf("expected replay with non-shadow DB to fail, got %v", err)
	}
}

func TestMaintenanceWindowLockContractAndConfigReader(t *testing.T) {
	host := NewFakeHost(nil, "/tmp/am-fake", 1700000000000)
	ctx := context.Background()

	held, unreadable, err := host.Maintenance.WindowHeld(ctx)
	if err != nil || held != nil || unreadable != nil {
		t.Fatalf("expected clear window, got held=%v unreadable=%v err=%v", held, unreadable, err)
	}

	host.Maintenance.SetHeld(&ports.WindowHeld{Resource: "restart", Owner: "agm", Fence: 7, ExpiresAt: "2026-12-08T08:00:00Z"})
	held, unreadable, err = host.Maintenance.WindowHeld(ctx)
	if err != nil || held == nil || held.Owner != "agm" || held.Fence != 7 || unreadable != nil {
		t.Fatalf("expected held window, got held=%+v unreadable=%+v err=%v", held, unreadable, err)
	}

	host.Maintenance.SetUnreadable(&ports.WindowUnreadable{Resource: "restart", Error: "db busy"})
	held, unreadable, err = host.Maintenance.WindowHeld(ctx)
	if err != nil || held != nil || unreadable == nil || unreadable.Resource != "restart" {
		t.Fatalf("expected unreadable window, got held=%+v unreadable=%+v err=%v", held, unreadable, err)
	}

	if _, err := host.SupervisorTurnOps.StartBotLockedWith(ctx, nil, ports.StartOpts{}); !errors.Is(err, &ports.PortError{Kind: ports.PortInvalidInput}) {
		t.Fatalf("expected nil guard rejection, got %v", err)
	}
	if _, err := host.SupervisorTurnOps.StopBotLockedIfIdle(ctx, nil); !errors.Is(err, &ports.PortError{Kind: ports.PortInvalidInput}) {
		t.Fatalf("expected nil guard rejection, got %v", err)
	}

	guard, err := host.BotLock.LockBot(ctx, "bot-1")
	if err != nil {
		t.Fatalf("LockBot: %v", err)
	}
	if _, err := host.SupervisorTurnOps.StartBotLockedWith(ctx, guard, ports.StartOpts{ResumeNative: true}); err != nil {
		t.Fatalf("StartBotLockedWith with held guard: %v", err)
	}
	stopped, err := host.SupervisorTurnOps.StopBotLockedIfIdle(ctx, guard)
	if err != nil || !stopped {
		t.Fatalf("StopBotLockedIfIdle: stopped=%v err=%v", stopped, err)
	}
	guard.Unlock()
	if _, err := host.SupervisorTurnOps.StopBotLockedIfIdle(ctx, guard); !errors.Is(err, &ports.PortError{Kind: ports.PortInvalidInput}) {
		t.Fatalf("expected unlocked guard rejection, got %v", err)
	}

	host.ConfigReader.SetPath("/etc/am/config.toml")
	if got := host.ConfigReader.Path(); got != "/etc/am/config.toml" {
		t.Fatalf("ConfigReader.Path=%q", got)
	}
	host.ConfigReader.SetSnapshot(ports.ConfigSnapshot{
		Listen: "127.0.0.1:7788",
		Identities: []ports.IdentityInfo{
			{Name: "work", Host: "local", Kind: "claude", Env: map[string]string{"K": "v"}},
			{Name: "shared", Kind: "claude"},
		},
		Hosts: []ports.HostCfgInfo{{Name: "mac", SSH: "mac.local"}},
		Agents: ports.AgentsConfig{
			InstructionsFile: "~/g.md",
			Projects:         map[string][]string{"p1": {"/a.md"}},
			UserTimeZone:     "Asia/Tokyo",
		},
		Codex: ports.CodexConfig{StopHook: true},
		Judge: ports.JudgeConfig{Enabled: true, Projects: []string{"*"}, TimeoutMS: 4000},
	})
	id, err := host.ConfigReader.Identity(ctx, "local", "work")
	if err != nil || id == nil || id.Kind != "claude" {
		t.Fatalf("ConfigReader.Identity: id=%+v err=%v", id, err)
	}
	id.Env["K"] = "mutated"
	idAgain, _ := host.ConfigReader.Identity(ctx, "local", "work")
	if idAgain.Env["K"] != "v" {
		t.Fatalf("ConfigReader.Identity must deep-copy env")
	}
	fallback, err := host.ConfigReader.Identity(ctx, "remote", "shared")
	if err != nil || fallback == nil || fallback.Name != "shared" {
		t.Fatalf("ConfigReader.Identity hostless fallback: id=%+v err=%v", fallback, err)
	}
	hcfg, err := host.ConfigReader.Host(ctx, "mac")
	if err != nil || hcfg == nil || hcfg.SSH != "mac.local" {
		t.Fatalf("ConfigReader.Host: host=%+v err=%v", hcfg, err)
	}
	agents, err := host.ConfigReader.AgentsFresh(ctx)
	if err != nil || agents.InstructionsFile != "~/g.md" || agents.TimeZone() != "Asia/Tokyo" {
		t.Fatalf("ConfigReader.AgentsFresh: agents=%+v err=%v", agents, err)
	}
	agents.Projects["p1"][0] = "/mutated.md"
	agents2, _ := host.ConfigReader.AgentsFresh(ctx)
	if agents2.Projects["p1"][0] != "/a.md" {
		t.Fatalf("ConfigReader.AgentsFresh must deep-copy projects")
	}
	snap, err := host.ConfigReader.Snapshot(ctx)
	if err != nil || !snap.Codex.StopHook || !snap.Judge.Enabled || snap.Judge.TimeoutMS != 4000 {
		t.Fatalf("ConfigReader.Snapshot: snap=%+v err=%v", snap, err)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := host.JudgeLLM.Evaluate(canceledCtx, ports.JudgeRequest{Kind: "stuck"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from JudgeLLM, got %v", err)
	}
}
