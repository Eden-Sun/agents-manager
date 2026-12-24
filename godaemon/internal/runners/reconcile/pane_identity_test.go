package reconcile

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func identityRun(pane string) db.Run {
	return db.Run{ID: "run-1", State: "running", PaneID: &pane}
}

func identityAgent(pane string) ports.HerdrAgentInfo {
	term := "term-theirs"
	kind := "id"
	return ports.HerdrAgentInfo{Name: "someone-else", Kind: "claude", PaneID: pane, TerminalID: &term,
		AgentSession: &ports.HerdrAgentSession{Kind: &kind, Value: "sess-theirs"}}
}

func TestMatchesRunRequiresPositiveOwnership(t *testing.T) {
	t.Parallel()
	pane := "pane-1"

	t.Run("pane only proof is not ownership", func(t *testing.T) {
		t.Parallel()
		if matchesRun(identityRun(pane), identityAgent(pane), false) {
			t.Fatal("an agent in the recorded pane alone must not match a run with no session, terminal or name")
		}
	})

	t.Run("recorded name proves ownership without a session", func(t *testing.T) {
		t.Parallel()
		run := identityRun(pane)
		name := "someone-else"
		run.AgentName = &name
		agent := identityAgent(pane)
		agent.AgentSession = nil
		agent.TerminalID = nil
		if !matchesRun(run, agent, false) {
			t.Fatal("an agent with the recorded name must match")
		}
	})

	t.Run("different recorded name is foreign even with a session", func(t *testing.T) {
		t.Parallel()
		run := identityRun(pane)
		name := "mine"
		run.AgentName = &name
		if matchesRun(run, identityAgent(pane), false) {
			t.Fatal("an agent with a different name must not match")
		}
	})

	t.Run("recorded session proves ownership in another pane", func(t *testing.T) {
		t.Parallel()
		run := identityRun(pane)
		sess := "sess-theirs"
		run.NativeSessionID = &sess
		if !matchesRun(run, identityAgent("pane-2"), false) {
			t.Fatal("an agent with the recorded session must match whereever its pane moved")
		}
	})
}
