package runtime

import (
	"context"
	"fmt"
	"testing"
)

func (g *rig) recoverAll(rc *Recovery) string {
	g.t.Helper()
	if err := rc.RecoverAll(context.Background()); err != nil {
		return RecoveryCode(err)
	}
	return ""
}

func (g *rig) runExit(run string) string {
	return g.scalar("SELECT state||':'||COALESCE(exit_reason,'') FROM runs WHERE id=?", run)
}

func TestD3b1DriverConsumesReceiptWithoutLeavingACursor(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	rc := g.restart()
	if !g.noCursor() {
		t.Fatal("cursor before recovery")
	}
	guard, err := g.rt.StartupGuard(context.Background(), rc.StartupReady, startupID)
	if err != nil {
		t.Fatal(err)
	}
	guard.Release()
	if code := g.recoverAll(rc); code != "" {
		t.Fatal(code)
	}
	guard, err = g.rt.StartupGuard(context.Background(), rc.StartupReady, startupID)
	if err != nil {
		t.Fatal(err)
	}
	guard.Release()
	if code := g.recoverAll(rc); code != "" {
		t.Fatal(code)
	}
	if g.turnStatus() != "completed" || g.assistants() != "1" || !g.noCursor() || g.runExit("r") != "exited:api_restart_abandoned" {
		t.Fatalf("%s %s %s", g.turnStatus(), g.assistants(), g.runExit("r"))
	}
}

func TestD3b1AbandonsOrphansWithoutReplayAndPreservesUnknownHold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ state, checkpoint string }{
		{"starting", "bad-json"},
		{"running", `{"messages":[],"responses":[],"api_pending":true,"tool_pending":null,"completed_tool_ids":[]}`},
		{"stopping", `{"messages":[],"responses":[],"api_pending":false,"tool_pending":"x","completed_tool_ids":[]}`},
	} {
		g := startupFixture(t, true)
		g.exec("DELETE FROM api_bot_join_receipts WHERE run_id='r'")
		g.exec("UPDATE api_bot_sessions SET checkpoint_json=? WHERE id='s'", c.checkpoint)
		g.exec("UPDATE runs SET state=? WHERE id='r'", c.state)
		rc := g.restart()
		if code := g.recoverAll(rc); code != "" {
			t.Fatalf("%s: %s", c.state, code)
		}
		if g.turnStatus() != "failed" || g.assistants() != "0" || g.ledger() != "unknown:null:123" || g.runExit("r") != "exited:api_restart_abandoned" || !g.noCursor() {
			t.Fatalf("%s: %s %s %s %s", c.state, g.turnStatus(), g.assistants(), g.ledger(), g.runExit("r"))
		}
		if code := g.recoverAll(rc); code != "" || g.ledger() != "unknown:null:123" {
			t.Fatalf("%s: second %s %s", c.state, code, g.ledger())
		}
	}
}

func TestD3b1UnresolvedReceiptAndStorageFailureDoNotAbandon(t *testing.T) {
	t.Parallel()
	g, raw := startupRawFixture(t, true)
	g.exec("UPDATE api_bot_sessions SET checkpoint_json='bad-json' WHERE id='s'")
	rc := g.restart()
	if code := g.recoverAll(rc); code != "api_startup_unresolved" || g.turnStatus() != "in_flight" || g.ledger() != "reserved:null:123" {
		t.Fatalf("%s %s %s", code, g.turnStatus(), g.ledger())
	}
	rawExec(t, raw, "DROP TABLE api_bot_join_receipts")
	if code := g.recoverAll(rc); code != "api_startup_storage" || g.turnStatus() != "in_flight" {
		t.Fatalf("%s %s", code, g.turnStatus())
	}
}

func TestD3b1StoppingPendingReceiptIsPreservedUnresolved(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	g.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	rc := g.restart()
	if code := g.recoverAll(rc); code != "api_startup_unresolved" {
		t.Fatal(code)
	}
	if s := g.scalar("SELECT state FROM api_bot_join_receipts WHERE run_id='r'"); s != "pending" || g.turnStatus() != "in_flight" || g.ledger() != "reserved:null:123" {
		t.Fatalf("%s %s %s", s, g.turnStatus(), g.ledger())
	}
}

func TestD3b1AbandonsAllRunsAcrossKeysetPagesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	for n := 0; n < 70; n++ {
		bot, run := fmt.Sprintf("d3b1-bot-%03d", n), fmt.Sprintf("d3b1-run-%03d", n)
		g.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?,'p',?,'claude-api','fake',?)", bot, bot, t0)
		g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES(?,?,'running',?)", run, bot, t0)
	}
	rc := g.restart()
	for i := 0; i < 2; i++ {
		if code := g.recoverAll(rc); code != "" {
			t.Fatal(code)
		}
	}
	if n := g.scalar("SELECT COUNT(*) FROM runs WHERE state='exited' AND exit_reason='api_restart_abandoned'"); n != "70" {
		t.Fatalf("%s", n)
	}
}

func TestD3b1BusyOrNotStartupCannotAbandonOrphan(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	g.exec("DELETE FROM api_bot_join_receipts WHERE run_id='r'")
	rc := g.restart()
	if code := g.recoverAll(g.recovery(true)); code != "api_startup_not_exclusive" {
		t.Fatal(code)
	}
	g.install(RunSpec{Key: FullKey{BotID: "b", RunID: "r", TurnID: "t"}})
	if code := g.recoverAll(rc); code != "api_startup_unresolved" || g.turnStatus() != "in_flight" || g.ledger() != "reserved:null:123" {
		t.Fatalf("%s %s %s", code, g.turnStatus(), g.ledger())
	}
}

func TestD3b1AppliedReceiptIsReadOnlyAndWriteFailureRollsBack(t *testing.T) {
	t.Parallel()
	g, raw := startupRawFixture(t, false)
	rawExec(t, raw, "CREATE TRIGGER reject_receipt_update BEFORE UPDATE ON api_bot_join_receipts BEGIN SELECT RAISE(ABORT,'fixture'); END")
	rawExec(t, raw, "CREATE TRIGGER reject_new_assistant BEFORE INSERT ON messages WHEN NEW.role='assistant' BEGIN SELECT RAISE(ABORT,'fixture'); END")
	rc := g.restart()
	if code := g.recoverAll(rc); code != "" || g.assistants() != "1" || !g.noCursor() {
		t.Fatalf("%s %s", code, g.assistants())
	}

	g, raw = startupRawFixture(t, true)
	g.exec("DELETE FROM api_bot_join_receipts WHERE run_id='r'")
	rawExec(t, raw, "CREATE TRIGGER reject_abandon BEFORE UPDATE OF state ON runs BEGIN SELECT RAISE(ABORT,'fixture'); END")
	rc = g.restart()
	if code := g.recoverAll(rc); code != "api_startup_storage" || g.turnStatus() != "in_flight" || g.ledger() != "reserved:null:123" {
		t.Fatalf("%s %s %s", code, g.turnStatus(), g.ledger())
	}
}

func TestD3b1AbandonPreservesTerminalAttemptsAndFailsQueuedTurn(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	g.exec("DELETE FROM api_bot_join_receipts WHERE run_id='r'")
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) SELECT 'd3b1-queued',conversation_id,run_id,'web','queued','pending',created_at FROM turns WHERE id='t'")
	for i, state := range []string{"recorded", "failed", "unknown"} {
		g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,estimated_microusd,pricing_version,created_at) SELECT ?,session_id,bot_id,run_id,turn_id,generation,?,'hash','fast',?,50,42,'fixture',created_at FROM api_bot_attempts WHERE run_id='r' LIMIT 1", fmt.Sprintf("terminal-%d", i), i+1, state)
	}
	rc := g.restart()
	if code := g.recoverAll(rc); code != "" {
		t.Fatal(code)
	}
	if got := g.scalar("SELECT group_concat(state||':'||estimated_microusd||':'||reserved_microusd, ',') FROM (SELECT * FROM api_bot_attempts WHERE id LIKE 'terminal-%' ORDER BY id)"); got != "recorded:42:50,failed:42:50,unknown:42:50" {
		t.Fatal(got)
	}
	if got := g.scalar("SELECT status||':'||delivery FROM turns WHERE id='d3b1-queued'"); got != "failed:failed" {
		t.Fatal(got)
	}
}

func TestD3b1RetiredAppliedArtifactDoesNotAuthorizeSuccessorCompletion(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, false)
	rc := g.restart()
	if code := g.recoverAll(rc); code != "" {
		t.Fatal(code)
	}
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('next-run','b','running',?)", t0)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) SELECT 'next-turn',conversation_id,'next-run','web','in_flight','ok',? FROM turns WHERE id='t'", t0)
	if code := g.recoverAll(rc); code != "" {
		t.Fatal(code)
	}
	if got := g.scalar("SELECT r.state||':'||t.status FROM runs r JOIN turns t ON t.run_id=r.id WHERE r.id='next-run'"); got != "exited:failed" {
		t.Fatal(got)
	}
	if g.assistants() != "1" || g.scalar("SELECT COUNT(*) FROM messages WHERE turn_id='next-turn' AND role='assistant'") != "0" {
		t.Fatal("successor completion")
	}
}

func TestD3b1FinalScanDetectsActiveRunBeforeCursor(t *testing.T) {
	t.Parallel()
	g, raw := startupRawFixture(t, true)
	g.exec("DELETE FROM api_bot_join_receipts WHERE run_id='r'")
	g.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('!earlier','p','earlier','claude-api','fake',?)", t0)
	rawExec(t, raw, "CREATE TRIGGER d3b1_insert_earlier AFTER UPDATE OF state ON runs WHEN NEW.exit_reason='api_restart_abandoned' BEGIN INSERT INTO runs(id,bot_id,state,started_at) VALUES('!earlier-run','!earlier','running','2026-01-01'); END")
	rc := g.restart()
	if code := g.recoverAll(rc); code != "api_startup_unresolved" {
		t.Fatal(code)
	}
	if s := g.scalar("SELECT state FROM runs WHERE id='!earlier-run'"); s != "running" {
		t.Fatal(s)
	}
}

func TestD3b1HistoricalAppliedStillRequiresStartupGuard(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, false)
	rc := g.restart()
	if code := g.recoverAll(rc); code != "" {
		t.Fatal(code)
	}
	g.rt.SetDependenciesInstalled(true)
	if code := g.recoverAll(rc); code != "api_startup_not_exclusive" || g.assistants() != "1" {
		t.Fatalf("%s %s", code, g.assistants())
	}
}
