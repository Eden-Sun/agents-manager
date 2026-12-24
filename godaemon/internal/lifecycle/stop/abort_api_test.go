package stop

import "testing"

func TestAbortingAnAPIBotTurnCancelsTheRunnerBeforeTheTurnIsClosed(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('ra','api','running','working','t')")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('ta','capi','ra','web','in_flight','ok','t')")
	out, err := e.s.AbortTurns(bg, "api", nil)
	if err != nil || len(out.Aborted) != 1 || out.Aborted[0] != "ta" || e.status("ta") != "failed" {
		t.Fatal(out, err, e.status("ta"))
	}
	want := APITurnKey{BotID: "api", RunID: "ra", TurnID: "ta"}
	if len(e.api.interrupted) != 1 || e.api.interrupted[0] != want {
		t.Fatalf("runner cancels %v, want %v", e.api.interrupted, want)
	}
	e.api.interrupted, e.api.err = nil, APIUnconfirmed
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('tb','capi','ra','web','in_flight','ok','t')")
	if out, err := e.s.AbortTurns(bg, "api", nil); err != nil || len(out.Aborted) != 1 || e.status("tb") != "failed" || len(e.api.interrupted) != 1 {
		t.Fatal("an unconfirmed cancel must not block the forced abort", out, err, e.status("tb"))
	}
	if out, err := e.s.AbortTurns(bg, "b", nil); err != nil || len(out.Aborted) != 0 || len(e.api.interrupted) != 1 {
		t.Fatal("a CLI bot must not reach the API runner", out, err)
	}
}
