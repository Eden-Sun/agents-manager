package relay

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type stubHerdr struct{}

func (stubHerdr) AgentList(context.Context, string, string) ([]ChildAgent, bool, error) {
	return nil, true, nil
}

type markedHerdr struct {
	stubHerdr
	mode ports.Mode
}

func (m markedHerdr) PortMode() ports.Mode { return m.mode }

func TestChildAuthProblemAllowsLiveMode(t *testing.T) {
	e := newEnv(t)

	live := &Deps{Store: e.store, Herdr: markedHerdr{mode: ports.ModeLive}, Mode: ports.ModeLive}
	if msg := live.ChildAuthProblem(); msg != "" {
		t.Fatalf("live mode with live Herdr: got %q, want empty", msg)
	}
	mismatch := &Deps{Store: e.store, Herdr: markedHerdr{mode: ports.ModeReplay}, Mode: ports.ModeLive}
	if msg := mismatch.ChildAuthProblem(); msg == "" {
		t.Fatal("live mode with replay Herdr: expected problem")
	}
	unmarked := &Deps{Store: e.store, Herdr: stubHerdr{}, Mode: ports.ModeLive}
	if msg := unmarked.ChildAuthProblem(); msg == "" {
		t.Fatal("live mode with unmarked Herdr: expected problem")
	}
	var nilDeps *Deps
	if msg := nilDeps.ChildAuthProblem(); msg == "" {
		t.Fatal("nil deps: expected problem")
	}
}
