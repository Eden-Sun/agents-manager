package hookproc

import (
	"maps"
	"testing"
)

func TestAWaitingSubagentInTheStatusLineBlocksTheRunAndClearsWithIt(t *testing.T) {
	t.Parallel()
	for _, pending := range []bool{true, false} {
		e := setup(t)
		e.agyTurn("t1", "say OK")
		e.sql("UPDATE runs SET agent_status = 'idle' WHERE id = 'rg'")
		state := agyStatePayload()
		state["agent_state"] = "working"
		state["tool_confirmation_pending"] = pending
		state["subagents"] = []any{map[string]any{"name": "w1", "status": "running"}, map[string]any{"name": "w2", "status": "waiting"}}
		e.agyProcess(state)
		if got := e.one("SELECT agent_status FROM runs WHERE id='rg'"); got != "blocked" {
			t.Fatal("a subagent waiting for approval blocks the run", pending, got)
		}
		if reason, ok := e.p.BlockedReasonOf("rg"); !ok || reason.Code != "agy_dialog" {
			t.Fatal(pending, reason, ok)
		}
		if !e.agyStatusCard().ToolPending {
			t.Fatal("the stored status reports the pending approval", pending)
		}
		cleared := maps.Clone(state)
		cleared["tool_confirmation_pending"] = false
		cleared["subagents"] = []any{map[string]any{"name": "w2", "status": "running"}}
		e.agyProcess(cleared)
		if got := e.one("SELECT agent_status FROM runs WHERE id='rg'"); got != "idle" {
			t.Fatal("the block lifts once no subagent waits", pending, got)
		}
	}
}
