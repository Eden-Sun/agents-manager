package portstest

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	_ ports.ApiBotPort         = (*FakeApiBotPort)(nil)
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

func TestMaintenanceWindowThreeStatesAndSupervisorTurnOps(t *testing.T) {
	host := NewFakeHost(nil, "/tmp/am-fake", 1700000000000)
	ctx := context.Background()

	held, unreadable, err := host.Maintenance.WindowHeld(ctx)
	if err != nil || held != nil || unreadable != nil {
		t.Fatalf("expected clear window, got held=%v unreadable=%v err=%v", held, unreadable, err)
	}

	host.Maintenance.SetHeld(&ports.WindowHeld{Resource: "restart", HeldBy: "agm", RetryAfter: 30})
	held, unreadable, err = host.Maintenance.WindowHeld(ctx)
	if err != nil || held == nil || held.HeldBy != "agm" || unreadable != nil {
		t.Fatalf("expected held window, got held=%+v unreadable=%+v err=%v", held, unreadable, err)
	}

	host.Maintenance.SetUnreadable(&ports.WindowUnreadable{Detail: "db busy", RetryAfter: 10})
	held, unreadable, err = host.Maintenance.WindowHeld(ctx)
	if err != nil || held != nil || unreadable == nil || unreadable.RetryAfter != 10 {
		t.Fatalf("expected unreadable window, got held=%+v unreadable=%+v err=%v", held, unreadable, err)
	}

	out, err := host.SupervisorTurnOps.PromptRelayedQueueable(ctx, "bot-1", "hi", "crid-1", nil, ports.QueueClassRelay)
	if err != nil || out.Delivery != "queued" || out.TurnID == "" {
		t.Fatalf("PromptRelayedQueueable: out=%+v err=%v", out, err)
	}
	stopped, err := host.SupervisorTurnOps.StopBotLockedIfIdle(ctx, "bot-1")
	if err != nil || !stopped {
		t.Fatalf("StopBotLockedIfIdle: stopped=%v err=%v", stopped, err)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := host.ApiBot.NativeStart(canceledCtx, "bot-1", ports.ApiNativeStartFresh); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from ApiBot, got %v", err)
	}
	if _, err := host.JudgeLLM.Evaluate(canceledCtx, ports.JudgeRequest{Kind: "stuck"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from JudgeLLM, got %v", err)
	}
}
