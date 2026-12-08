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

	host.ConfigReader.SetSnapshot(ports.ConfigSnapshot{
		Listen:     "127.0.0.1:7788",
		Identities: []ports.IdentityInfo{{Name: "work", Host: "local", Kind: "claude"}},
		Hosts:      []ports.HostCfgInfo{{Name: "mac", SSH: "mac.local"}},
	})
	id, err := host.ConfigReader.Identity(ctx, "local", "work")
	if err != nil || id == nil || id.Kind != "claude" {
		t.Fatalf("ConfigReader.Identity: id=%+v err=%v", id, err)
	}
	hcfg, err := host.ConfigReader.Host(ctx, "mac")
	if err != nil || hcfg == nil || hcfg.SSH != "mac.local" {
		t.Fatalf("ConfigReader.Host: host=%+v err=%v", hcfg, err)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := host.JudgeLLM.Evaluate(canceledCtx, ports.JudgeRequest{Kind: "stuck"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from JudgeLLM, got %v", err)
	}
}
