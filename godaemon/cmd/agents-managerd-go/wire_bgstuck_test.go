package main

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/bgstuck"
)

func TestBackgroundStuckIsARestartableLoopOnTheCoreCounts(t *testing.T) {
	c := shadowCore(t, nil)
	n := 0
	for _, l := range c.loops {
		if l.name == bgstuck.LoopName {
			n++
			if !l.restartable {
				t.Fatal("background-stuck must restart after a panic (Rust spawn_restartable)")
			}
		}
	}
	if n != 1 || knownLoops[bgstuck.LoopName] == "" {
		t.Fatalf("background-stuck registered %d times, known=%q", n, knownLoops[bgstuck.LoopName])
	}
	d := bgStuckDeps(c)
	if d.Jobs != c.bgCounts || d.Store != c.store || d.Clock != c.rt.Clock {
		t.Fatal("background-stuck must read the one core BackgroundCounts, store and clock")
	}
}

func TestBackgroundStuckPromptIsUnavailableUntilTheOrchestratorIsWired(t *testing.T) {
	c := shadowCore(t, nil)
	from := "daemon"
	if c.lcSend.send != nil && c.lcSend.send.Orchestrator != nil {
		_, err := bgStuckPrompt{c}.PromptFromAPIQueueIfBusy(context.Background(), "nobody", "x", "crid", nil, prompt.DaemonNoticeRelay(&from), false, nil)
		var pe *ports.PortError
		if errors.As(err, &pe) && pe.Kind == ports.PortUnavailable && pe.Message == "background stuck notice: prompt.Orchestrator is not wired" {
			t.Fatalf("a wired orchestrator must be used: %v", err)
		}
	}
	c.lcSend.send = nil
	_, err := bgStuckPrompt{c}.PromptFromAPIQueueIfBusy(context.Background(), "b", "x", "crid", nil, prompt.DaemonNoticeRelay(&from), false, nil)
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable {
		t.Fatalf("unwired orchestrator: %v", err)
	}
}
