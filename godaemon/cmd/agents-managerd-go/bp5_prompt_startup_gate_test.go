package main

import (
	"context"
	"net/http"
	"testing"
)

func (e *bp4Env) openAPIGate() {
	e.t.Helper()
	e.c.state.Startup.SetReady(false)
	if err := apibotStep(e.t, e.c).run(context.Background()); err != nil || !e.c.apibot.gate.Ready() {
		e.t.Fatalf("startup barrier: %v ready=%v", err, e.c.apibot.gate.Ready())
	}
	e.c.state.Startup.SetReady(true)
}

func (e *bp4Env) sweep() { e.c.api.relay.deps.Sweep(context.Background()) }

func (e *bp4Env) sentTo(bot string) (turns, prompts int) {
	e.t.Helper()
	return e.count("SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=?", bot),
		e.count("SELECT COUNT(*) FROM messages m JOIN conversations c ON c.id=m.conversation_id WHERE c.bot_id=? AND m.role='user'", bot)
}

func (e *bp4Env) wantSent(when, bot string, want int) {
	e.t.Helper()
	if turns, prompts := e.sentTo(bot); turns != want || prompts != want {
		e.t.Fatalf("%s: %d turns and %d prompts of %s, want %d", when, turns, prompts, bot, want)
	}
}

func TestARequestToAnAPIBotWaitsForTheStartupGateAndIsThenSentOnce(t *testing.T) {
	for bot, reason := range map[string]string{"bp4-claude": "api_bot_disabled", "bp4-openai": "openai_not_configured"} {
		t.Run(bot, func(t *testing.T) {
			e := bp4Core(t)
			e.write(bp4Roomy)
			e.running(bot)
			apibotExec(t, e.c, "UPDATE runs SET agent_status='working' WHERE bot_id='bp4-mgr'")
			if e.c.apibot.gate.Ready() {
				t.Fatal("the gate is closed until the barrier ran")
			}
			code, v := e.consult(bot, "bp5-gate")
			if code != http.StatusAccepted || v["delivery"] != "pending" || v["turn_id"] != nil {
				t.Fatalf("%d %v", code, v)
			}
			request := v["request_id"].(string)
			e.sweep()
			e.wantSent("while the gate is closed", bot, 0)
			if state := apibotScalar(t, e.c, "SELECT state FROM relay_requests WHERE id=?", request); state != "pending" {
				t.Fatalf("state %s before the gate opened", state)
			}
			e.openAPIGate()
			e.wantSent("by the startup recovery itself", bot, 0)
			if reason := apibotScalar(t, e.c, "SELECT state||' '||exit_reason FROM runs WHERE bot_id=?", bot); reason != "exited api_restart_abandoned" {
				t.Fatalf("the run left over from before the restart: %s", reason)
			}
			apibotExec(t, e.c, "INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('bp5-restarted',?,'running','idle','t')", bot)
			e.sweep()
			e.wantSent("after the gate opened", bot, 1)
			if n := e.count("SELECT COUNT(*) FROM turns WHERE client_request_id='relay-request:'||?", request); n != 1 {
				t.Fatalf("%d turns carry the request's delivery key", n)
			}
			if got := apibotScalar(t, e.c, "SELECT status||' '||delivery||' '||start_error FROM turns WHERE client_request_id='relay-request:'||?", request); got != "failed failed "+reason {
				t.Fatalf("a turn these settings refuse is settled at once: %s", got)
			}
			for range 4 {
				e.sweep()
			}
			if state := apibotScalar(t, e.c, "SELECT state FROM relay_requests WHERE id=?", request); state != "answered" {
				t.Fatalf("state %s after its turn was refused", state)
			}
			if code, v := e.consult(bot, "bp5-gate"); code != http.StatusOK || v["request_id"] != request {
				t.Fatalf("resend: %d %v", code, v)
			}
			e.wantSent("after more sweeps and a resend", bot, 1)
			if n := e.count("SELECT COUNT(*) FROM relay_requests"); n != 1 {
				t.Fatalf("%d requests", n)
			}
		})
	}
}

func TestARequestToABusyAPIBotIsSentOnceItsTurnEnds(t *testing.T) {
	e := bp4Core(t)
	e.write(bp4Roomy)
	e.openAPIGate()
	e.running("bp4-claude")
	apibotExec(t, e.c, "INSERT INTO conversations(id,bot_id,created_at) VALUES('bp5-conv','bp4-claude','t')")
	apibotExec(t, e.c, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('bp5-busy','bp5-conv','bp4-run-bp4-claude','web','in_flight','ok','t')")
	code, v := e.consult("bp4-claude", "bp5-busy")
	if code != http.StatusAccepted || v["delivery"] != "pending" {
		t.Fatalf("%d %v", code, v)
	}
	e.sweep()
	if n := e.count("SELECT COUNT(*) FROM turns"); n != 1 {
		t.Fatalf("%d turns while the bot is busy", n)
	}
	apibotExec(t, e.c, "UPDATE turns SET status='completed',completed_at='t' WHERE id='bp5-busy'")
	e.sweep()
	e.sweep()
	if n := e.count("SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id='bp4-claude' AND t.client_request_id='relay-request:'||?", v["request_id"]); n != 1 {
		t.Fatalf("%d deliveries after the bot became idle", n)
	}
}

func TestAStoppedAPIBotBehindAClosedGateIsNotStarted(t *testing.T) {
	e := bp4Core(t)
	e.write(bp4Roomy)
	deny := e.c.deny.Calls()
	code, v := e.consult("bp4-claude", "bp5-stopped")
	if code != http.StatusAccepted || v["delivery"] != "failed" || v["error"] != "start_failed:api_native_start_unconfirmed" {
		t.Fatalf("%d %v", code, v)
	}
	e.nothingStartedOrSent("bp4-claude", 0, deny)
}
