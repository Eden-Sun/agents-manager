package runtime

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	t0                = "2026-01-01T00:00:00.000Z"
	settledCheckpoint = `{"messages":[],"responses":[],"api_pending":false,"tool_pending":null,"completed_tool_ids":[]}`
	pendingAPICheckpt = `{"messages":[],"responses":[],"api_pending":true,"tool_pending":null,"completed_tool_ids":[]}`
)

func (g *rig) recovery(ready bool) *Recovery {
	return &Recovery{Runtime: g.rt, Store: g.store, StartupReady: func() bool { return ready }}
}

func (g *rig) setRun(state string) {
	g.exec("DELETE FROM turns")
	g.exec("DELETE FROM runs")
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r','b',?,?)", state, t0)
}

func (g *rig) turn(id, status, delivery string) {
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,'c','r','web',?,?,?)", id, status, delivery, t0)
}

func (g *rig) session(owner string, revision int64, checkpoint string) {
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('s','b','r',?,1,?,?,?,?,?)", owner, revision, checkpoint, t0, t0, db.IsoIn(3600))
}

func (g *rig) receipt(turn string, revision int64, outcome string, text any, state string) {
	var processed any = t0
	if state == "pending" {
		processed = nil
	}
	g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) VALUES('s','b','r',?,1,?,?,?,?,?,?)", turn, revision, outcome, text, state, t0, processed)
}

func (g *rig) message(id, turn, content string) {
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,'c',?,'assistant',?,'transcript',?)", id, turn, content, t0)
}

func (g *rig) scalar(query string, args ...any) string {
	g.t.Helper()
	var out string
	err := g.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&out)
		}
		return rows.Err()
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

func (g *rig) stoppedHistory() {
	g.setRun("stopped")
	g.turn("t1", "completed", "ok")
	g.turn("t2", "completed", "ok")
	g.session("t2", 2, "{}")
	g.receipt("t1", 1, "completed", "first", "applied")
	g.receipt("t2", 2, "completed", "latest", "applied")
	g.message("m1", "t1", "first")
	g.message("m2", "t2", "latest")
	g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('a','s','b','r','t2',1,0,'fixture','standard','unknown',123,'fixture',?)", t0)
}

func TestHistoricalAppliedReceiptsAreCheckedWithoutWrites(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.stoppedHistory()
	rc := g.recovery(false)
	if err := rc.RecoverAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.scalar("SELECT count(*) FROM messages WHERE role='assistant'") != "2" || g.scalar("SELECT reserved_microusd FROM api_bot_attempts WHERE id='a'") != "123" {
		t.Fatal("recovery of settled history must not write")
	}
	g.exec("UPDATE messages SET content='conflict' WHERE id='m1'")
	if err := rc.RecoverAll(context.Background()); RecoveryCode(err) != "api_startup_unresolved" {
		t.Fatalf("%v", err)
	}
	g.exec("UPDATE messages SET content='first' WHERE id='m1'")
	g.exec("UPDATE api_bot_join_receipts SET revision=3 WHERE turn_id='t1'")
	if err := rc.RecoverAll(context.Background()); RecoveryCode(err) != "api_startup_unresolved" {
		t.Fatalf("%v", err)
	}
	g.exec("UPDATE api_bot_join_receipts SET revision=1,generation=2 WHERE turn_id='t1'")
	if err := rc.RecoverAll(context.Background()); RecoveryCode(err) != "api_startup_unresolved" {
		t.Fatalf("%v", err)
	}
	g.exec("UPDATE api_bot_join_receipts SET generation=1 WHERE turn_id='t1'")
}

func TestSupersededReceiptInAStoppingRunDoesNotQuarantine(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setRun("stopping")
	g.turn("a", "completed", "ok")
	g.turn("b", "failed", "ok")
	g.turn("c", "in_flight", "pending")
	g.session("b", 2, settledCheckpoint)
	g.receipt("a", 1, "completed", "first", "applied")
	g.receipt("b", 2, "failed", nil, "applied")
	g.message("m", "a", "first")
	if err := g.recovery(false).RecoverAll(context.Background()); err != nil {
		t.Fatalf("%v", err)
	}
	if g.scalar("SELECT state FROM runs WHERE id='r'") != "exited" || g.scalar("SELECT status FROM turns WHERE id='c'") != "failed" {
		t.Fatal("abandon must close the run and the in-flight turn")
	}
}

func TestRunningRunWithAFailedOwnerAndOnlyUnknownAttemptsDoesNotQuarantine(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setRun("running")
	g.turn("a", "completed", "ok")
	g.turn("b", "failed", "ok")
	g.turn("c", "failed", "ok")
	g.session("c", 3, settledCheckpoint)
	g.receipt("a", 1, "completed", "first", "applied")
	g.receipt("b", 2, "failed", nil, "applied")
	g.receipt("c", 3, "failed", nil, "applied")
	g.message("m", "a", "first")
	g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at) VALUES('x','s','b','r','c',1,0,'fixture','standard','unknown',5,'fixture',?)", t0)
	if err := g.recovery(false).RecoverAll(context.Background()); err != nil {
		t.Fatalf("%v", err)
	}
	if g.scalar("SELECT state FROM runs WHERE id='r'") != "exited" {
		t.Fatal("the stale running run must be abandoned")
	}
}

func TestRecoveryRefusesAfterStartupReadyAndBadBounds(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	if err := g.recovery(true).RecoverAll(context.Background()); RecoveryCode(err) != "api_startup_not_exclusive" {
		t.Fatalf("%v", err)
	}
	if _, err := g.recovery(false).RecoverPage(context.Background(), nil, 0, false); RecoveryCode(err) != "api_startup_bounds" {
		t.Fatalf("%v", err)
	}
}

func TestAbandonmentRefusesARunWithAPendingReceiptOrAnAnsweredTurn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setRun("running")
	g.turn("t", "in_flight", "pending")
	g.session("t", 1, pendingAPICheckpt)
	g.receipt("t", 1, "completed", "x", "pending")
	if err := g.recovery(false).AbandonAll(context.Background()); RecoveryCode(err) != "api_startup_unresolved" {
		t.Fatalf("%v", err)
	}
	g.exec("DELETE FROM api_bot_join_receipts")
	g.message("m", "t", "partial")
	if err := g.recovery(false).AbandonAll(context.Background()); RecoveryCode(err) != "api_startup_unresolved" {
		t.Fatalf("%v", err)
	}
	if g.scalar("SELECT state FROM runs WHERE id='r'") != "running" {
		t.Fatal("a refused abandonment must roll back")
	}
}

func TestAbandonmentClosesAnUnansweredRunAndItsTurns(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	if err := g.recovery(false).AbandonAll(context.Background()); err != nil {
		t.Fatalf("%v", err)
	}
	if g.scalar("SELECT state||':'||exit_reason FROM runs WHERE id='r'") != "exited:api_restart_abandoned" || g.scalar("SELECT status FROM turns WHERE id='t'") != "failed" {
		t.Fatal("abandon")
	}
}

func liveOwnerFixture(g *rig, receiptState string) core.AdapterIdentity {
	g.setRun("running")
	g.turn("t", "completed", "ok")
	g.session("t", 1, settledCheckpoint)
	g.receipt("t", 1, "completed", "answer", receiptState)
	g.message("m", "t", "answer")
	return core.AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}
}

func TestRestoreInstallsTheCursorOnceAndIsIdempotent(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	id := liveOwnerFixture(g, "applied")
	rc := g.recovery(false)
	page, err := rc.RecoverPage(context.Background(), nil, 10, true)
	if err != nil || page.Counts.Restored != 1 || page.Counts.AlreadyApplied != 1 {
		t.Fatalf("%+v %v", page.Counts, err)
	}
	if cur, ok := g.rt.SessionCursorOf("b"); !ok || cur.Identity != id || cur.Revision != 1 {
		t.Fatalf("%+v", cur)
	}
	page, err = rc.RecoverPage(context.Background(), nil, 10, true)
	if err != nil || page.Counts.AlreadyCurrent != 1 || page.Counts.Restored != 0 {
		t.Fatalf("%+v %v", page.Counts, err)
	}
}

func TestRestoreFencesWhenADifferentCursorIsAlreadyInstalled(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	liveOwnerFixture(g, "applied")
	other := cursorOf()
	other.Revision = 9
	g.rt.PutSessionCursor(other)
	page, err := g.recovery(false).RecoverPage(context.Background(), nil, 10, true)
	if err != nil || page.Counts.Fenced != 1 || page.Counts.Restored != 0 {
		t.Fatalf("%+v %v", page.Counts, err)
	}
	if cur, _ := g.rt.SessionCursorOf("b"); cur.Revision != 9 {
		t.Fatal("an existing cursor must not be replaced")
	}
}

func TestRestoreRaceWithACursorChangeFencesAndLeavesTheNewCursor(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	liveOwnerFixture(g, "applied")
	rc := g.recovery(false)
	rc.Hooks.BeforeCursorCAS = func(string) {
		c := cursorOf()
		c.Revision = 44
		g.rt.PutSessionCursor(c)
	}
	page, err := rc.RecoverPage(context.Background(), nil, 10, true)
	if err != nil || page.Counts.Fenced != 1 || page.Counts.Restored != 0 {
		t.Fatalf("%+v %v", page.Counts, err)
	}
	if cur, _ := g.rt.SessionCursorOf("b"); cur.Revision != 44 {
		t.Fatal("the concurrent cursor must survive")
	}
}

func TestRestoreIsUnresolvedWhenTheCheckpointIsNotSettled(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	liveOwnerFixture(g, "applied")
	g.exec("UPDATE api_bot_sessions SET checkpoint_json=?", pendingAPICheckpt)
	page, err := g.recovery(false).RecoverPage(context.Background(), nil, 10, true)
	if err != nil || page.Counts.Unresolved != 1 || page.Counts.Restored != 0 {
		t.Fatalf("%+v %v", page.Counts, err)
	}
	if _, ok := g.rt.SessionCursorOf("b"); ok {
		t.Fatal("no cursor from an unsettled checkpoint")
	}
}

func TestPendingReceiptIsConsumedDuringRecovery(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setRun("running")
	g.turn("t", "in_flight", "ok")
	g.session("t", 1, settledCheckpoint)
	g.receipt("t", 1, "completed", "answer", "pending")
	page, err := g.recovery(false).RecoverPage(context.Background(), nil, 10, true)
	if err != nil || page.Counts.Applied != 1 || page.Counts.Restored != 1 {
		t.Fatalf("%+v %v", page.Counts, err)
	}
	if g.scalar("SELECT state FROM api_bot_join_receipts WHERE turn_id='t'") != "applied" || g.scalar("SELECT status FROM turns WHERE id='t'") != "completed" {
		t.Fatal("the pending receipt must be applied")
	}
}

func TestOrphanReceiptWithoutAnOwnerIsFencedNotApplied(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setRun("running")
	g.turn("t", "in_flight", "pending")
	g.turn("other", "completed", "ok")
	g.session("other", 2, settledCheckpoint)
	g.receipt("t", 1, "completed", "answer", "pending")
	page, err := g.recovery(false).RecoverPage(context.Background(), nil, 10, true)
	if err != nil || page.Counts.Fenced != 1 || page.Counts.Applied != 0 {
		t.Fatalf("%+v %v", page.Counts, err)
	}
	if g.scalar("SELECT state FROM api_bot_join_receipts WHERE turn_id='t'") != "fenced" {
		t.Fatal("stale receipts must be fenced")
	}
}

func TestStartupGuardBusyCountsAsUnresolved(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	liveOwnerFixture(g, "applied")
	g.rt.hasDeps.Store(false)
	g.install(RunSpec{Key: FullKey{BotID: "b", RunID: "r", TurnID: "t"}})
	page, err := g.recovery(false).RecoverPage(context.Background(), nil, 10, true)
	if err != nil || page.Counts.Unresolved != 1 {
		t.Fatalf("%+v %v", page.Counts, err)
	}
}

func TestBarrierRunsRecoveryThenPruneAndOpensTheGate(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setRun("stopped")
	g.exec("DELETE FROM api_bot_sessions")
	steps := RecoverySteps{Recovery: g.recovery(false), Bots: func(context.Context) (bool, error) { return true, nil }, Shutdown: func() bool { return false }}
	gate := NewStartupGate()
	gate.Barrier(context.Background(), steps)
	if !gate.Ready() {
		t.Fatal("clean recovery must open the gate")
	}
	g.setRun("running")
	g.turn("t9", "in_flight", "pending")
	g.session("t9", 1, pendingAPICheckpt)
	g.receipt("t9", 1, "completed", "x", "pending")
	g.exec("UPDATE api_bot_sessions SET expires_at='2000-01-01T00:00:00.000Z'")
	gate2 := NewStartupGate()
	gate2.Barrier(context.Background(), steps)
	if gate2.Ready() {
		t.Fatal("an unresolved receipt must quarantine")
	}
}

func TestPruneIsBlockedByAnUnappliedReceiptOnAnExpiredSession(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setRun("stopped")
	g.turn("t", "failed", "ok")
	g.session("t", 1, settledCheckpoint)
	g.exec("UPDATE api_bot_sessions SET expires_at='2000-01-01T00:00:00.000Z'")
	g.receipt("t", 1, "failed", nil, "fenced")
	if got := g.recovery(false).Prune(context.Background()); got != "api_startup_retention_unresolved" {
		t.Fatalf("%q", got)
	}
	g.exec("DELETE FROM api_bot_join_receipts")
	if got := g.recovery(false).Prune(context.Background()); got != "" {
		t.Fatalf("%q", got)
	}
	if g.scalar("SELECT count(*) FROM api_bot_sessions") != "0" {
		t.Fatal("an expired session must be pruned")
	}
}

func settledState(provider *string, mutate func(*core.State)) *core.State {
	s := &core.State{CompletedToolIDs: map[string]struct{}{}, Provider: provider}
	mutate(s)
	return s
}

func TestStartupContextSettled(t *testing.T) {
	t.Parallel()
	openaiID := openai.ID
	toolUse := func(role, typ, key, id string) core.Message {
		return core.Message{Role: role, Content: []any{map[string]any{"type": typ, key: id, "content": "ok"}}}
	}
	done := func(ids ...string) map[string]struct{} {
		m := map[string]struct{}{}
		for _, id := range ids {
			m[id] = struct{}{}
		}
		return m
	}
	pending := "t"
	cases := []struct {
		name        string
		state       *core.State
		ownerFailed bool
		want        bool
	}{
		{"empty", settledState(nil, func(*core.State) {}), false, true},
		{"api pending", settledState(nil, func(s *core.State) { s.APIPending = true }), false, false},
		{"api pending but owner failed", settledState(nil, func(s *core.State) { s.APIPending = true }), true, true},
		{"tool pending is never relaxed", settledState(nil, func(s *core.State) { s.ToolPending = &pending }), true, false},
		{"paired", settledState(nil, func(s *core.State) {
			s.Messages = []core.Message{toolUse("assistant", "tool_use", "id", "x"), toolUse("user", "tool_result", "tool_use_id", "x")}
			s.CompletedToolIDs = done("x")
		}), false, true},
		{"declared without result", settledState(nil, func(s *core.State) {
			s.Messages = []core.Message{toolUse("assistant", "tool_use", "id", "x")}
			s.CompletedToolIDs = done("x")
		}), false, false},
		{"declared not completed", settledState(nil, func(s *core.State) {
			s.Messages = []core.Message{toolUse("assistant", "tool_use", "id", "x"), toolUse("user", "tool_result", "tool_use_id", "x")}
		}), false, false},
		{"result without declaration", settledState(nil, func(s *core.State) {
			s.Messages = []core.Message{toolUse("user", "tool_result", "tool_use_id", "x")}
		}), false, false},
		{"openai empty", settledState(&openaiID, func(*core.State) {}), false, true},
		{"openai call not completed", settledState(&openaiID, func(s *core.State) {
			s.Responses = []core.Response{{Content: []any{map[string]any{"type": "function_call", "call_id": "c1"}}}}
		}), false, false},
	}
	for _, c := range cases {
		if got := StartupContextSettled(c.state, c.ownerFailed); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestOlderAppliedReceiptWithAnInFlightOwnerDoesNotQuarantine(t *testing.T) {
	t.Parallel()
	for _, delivery := range []string{"ok", "pending"} {
		g := newRig(t, nil)
		g.setRun("running")
		g.turn("t1", "completed", "ok")
		g.turn("t2", "in_flight", delivery)
		g.session("t2", 2, settledCheckpoint)
		g.receipt("t1", 1, "completed", "first", "applied")
		g.message("m1", "t1", "first")
		rc := g.recovery(false)
		if err := rc.RecoverAll(context.Background()); err != nil {
			t.Fatalf("delivery %s: %v", delivery, err)
		}
		if g.scalar("SELECT state FROM runs WHERE id='r'") != "exited" || g.scalar("SELECT status FROM turns WHERE id='t2'") != "failed" {
			t.Fatalf("delivery %s: abandon must close the run and the in-flight owner", delivery)
		}
		if err := rc.RecoverAll(context.Background()); err != nil {
			t.Fatalf("delivery %s: second boot: %v", delivery, err)
		}
	}
}

func TestInFlightOwnerWithAPendingReceiptStillQuarantines(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.setRun("running")
	g.turn("t1", "completed", "ok")
	g.turn("t2", "in_flight", "ok")
	g.session("t2", 2, pendingAPICheckpt)
	g.receipt("t1", 1, "completed", "first", "applied")
	g.receipt("t2", 2, "completed", "second", "pending")
	g.message("m1", "t1", "first")
	if err := g.recovery(false).RecoverAll(context.Background()); RecoveryCode(err) != "api_startup_unresolved" {
		t.Fatalf("%v", err)
	}
}

func (g *rig) twoRunSession(ownerDelivery string) {
	g.exec("DELETE FROM turns")
	g.exec("DELETE FROM runs")
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r0','b','exited',?)", t0)
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r1','b','running',?)", t0)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t0','c','r0','web','completed','ok',?)", t0)
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t1','c','r1','web','in_flight',?,?)", ownerDelivery, t0)
	g.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,revision,checkpoint_json,created_at,updated_at,expires_at) VALUES('s','b','r1','t1',2,2,?,?,?,?)", settledCheckpoint, t0, t0, db.IsoIn(3600))
	g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at,processed_at) VALUES('s','b','r0','t0',1,1,'completed','first','applied',?,?)", t0, t0)
	g.message("m0", "t0", "first")
}

func TestReceiptOfAnEarlierRunWithAnInFlightOwnerInTheLiveRunDoesNotQuarantine(t *testing.T) {
	t.Parallel()
	for _, delivery := range []string{"ok", "pending"} {
		g := newRig(t, nil)
		g.twoRunSession(delivery)
		rc := g.recovery(false)
		if err := rc.RecoverAll(context.Background()); err != nil {
			t.Fatalf("delivery %s: %v", delivery, err)
		}
		if g.scalar("SELECT state FROM runs WHERE id='r1'") != "exited" || g.scalar("SELECT status FROM turns WHERE id='t1'") != "failed" {
			t.Fatalf("delivery %s: abandon must close the live run and its in-flight owner", delivery)
		}
		if err := rc.RecoverAll(context.Background()); err != nil {
			t.Fatalf("delivery %s: second boot: %v", delivery, err)
		}
	}
}

func TestReceiptOfAnEarlierRunStillQuarantinesWhenTheOwnerIsNotCleanlyInFlight(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]string{
		"pending receipt on the owner": "INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,state,created_at) VALUES('s','b','r1','t1',2,2,'completed','second','pending','" + t0 + "')",
		"owner run not live":           "UPDATE runs SET state='exited' WHERE id='r1'",
		"receipt not older":            "UPDATE api_bot_join_receipts SET revision=2 WHERE turn_id='t0'",
		"receipt text conflict":        "UPDATE messages SET content='conflict' WHERE id='m0'",
	} {
		g := newRig(t, nil)
		g.twoRunSession("ok")
		g.exec(mutate)
		if err := g.recovery(false).RecoverAll(context.Background()); RecoveryCode(err) != "api_startup_unresolved" {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
