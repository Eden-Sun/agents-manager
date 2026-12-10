package runtime

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestFreshRuntimeRecoversTrueJoinPendingReceiptOnceAndPreservesHold(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	if s := g.scalar("SELECT state FROM api_bot_join_receipts"); s != "pending" {
		t.Fatalf("fixture receipt %q", s)
	}
	rc := g.restart()
	if g.turnStatus() != "in_flight" || !g.noCursor() {
		t.Fatal("restart state")
	}
	first := g.recover(rc)
	if first.Scanned != 1 || first.Applied != 1 || first.Restored != 1 {
		t.Fatalf("%+v", first)
	}
	if g.turnStatus() != "completed" || g.assistants() != "1" || g.ledger() != "unknown:null:123" {
		t.Fatalf("%s %s %s", g.turnStatus(), g.assistants(), g.ledger())
	}
	second := g.recover(rc)
	if second.Applied != 0 || second.AlreadyApplied != 1 || second.AlreadyCurrent != 1 || g.assistants() != "1" {
		t.Fatalf("%+v", second)
	}
	if cur, ok := g.rt.SessionCursorOf("b"); !ok || cur.Identity != startupID || cur.Revision != 0 {
		t.Fatalf("%+v %v", cur, ok)
	}
}

func TestAppliedLostAckIsReadOnlyAndCursorRestoreIsIdempotent(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, false)
	rc := g.restart()
	before := g.ledger()
	first := g.recover(rc)
	if first.Applied != 0 || first.AlreadyApplied != 1 || first.Restored != 1 {
		t.Fatalf("%+v", first)
	}
	if g.ledger() != before || g.assistants() != "1" {
		t.Fatal("read only")
	}
	if again := g.recover(rc); again.AlreadyCurrent != 1 || g.ledger() != before {
		t.Fatalf("%+v", again)
	}
}

func TestUnsafeCheckpointsDoNotSettleCostOrFabricateCompletion(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		`{"messages":[],"responses":[],"api_pending":true,"tool_pending":null,"completed_tool_ids":[]}`,
		`{"messages":[],"responses":[],"api_pending":false,"tool_pending":"unknown-tool","completed_tool_ids":[]}`,
		`{"messages":[],"responses":[],"api_pending":false,"tool_pending":null,"completed_tool_ids":[],"PRIVATE_UNKNOWN_SENTINEL":"secret"}`,
		`{"messages":[false],"responses":[],"api_pending":false,"tool_pending":null,"completed_tool_ids":[]}`,
		`{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"unfinished","name":"bash","input":{"command":"not executed"}}]}],"responses":[],"api_pending":false,"tool_pending":null,"completed_tool_ids":[]}`,
	} {
		g := startupFixture(t, true)
		g.exec("UPDATE api_bot_sessions SET checkpoint_json=? WHERE id='s'", value)
		rc := g.restart()
		before := g.ledger()
		got := g.recover(rc)
		if got.Unresolved != 1 || g.ledger() != before || g.turnStatus() != "in_flight" || g.assistants() != "0" || !g.noCursor() {
			t.Fatalf("%s: %+v ledger=%s", value, got, g.ledger())
		}
	}
}

func TestAbsentReceiptNeverUsesCheckpointAsCompletionProof(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	g.exec("DELETE FROM api_bot_join_receipts")
	rc := g.restart()
	before := g.ledger()
	if got := g.recover(rc); got.Scanned != 0 || g.ledger() != before {
		t.Fatalf("%+v", got)
	}
	guard, err := g.rt.StartupGuard(context.Background(), rc.StartupReady, startupID)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	restored, err := rc.RestoreCursor(context.Background(), startupID, 0, guard)
	if err != nil || restored != RestoreUnresolved || !g.noCursor() || g.turnStatus() != "in_flight" {
		t.Fatalf("%v %v", restored, err)
	}
}

func TestStaleOwnerGenerationRevisionStopAndExpiryOnlyFenceReceipt(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{
		"UPDATE api_bot_sessions SET generation=2",
		"UPDATE api_bot_sessions SET revision=1",
		"UPDATE api_bot_sessions SET owner_turn_id=NULL",
		"UPDATE api_bot_sessions SET retired_at='retired'",
		"UPDATE api_bot_sessions SET expires_at='2000-01-01T00:00:00Z'",
		"UPDATE runs SET state='stopping'",
		"UPDATE bots SET deleted_at='deleted'",
		"UPDATE bots SET kind='codex'",
	} {
		g := startupFixture(t, true)
		g.exec(mutation)
		rc := g.restart()
		before := g.ledger()
		got := g.recover(rc)
		if got.Fenced != 1 || g.ledger() != before || g.turnStatus() != "in_flight" || g.assistants() != "0" || !g.noCursor() {
			t.Fatalf("%s: %+v", mutation, got)
		}
		if s := g.scalar("SELECT state FROM api_bot_join_receipts"); s != "fenced" {
			t.Fatalf("%s: receipt %s", mutation, s)
		}
	}
}

func TestForgedReceiptIdentityCannotClaimADifferentOwner(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{
		"UPDATE api_bot_join_receipts SET bot_id='other-b'",
		"UPDATE api_bot_join_receipts SET run_id='other-r'",
		"UPDATE api_bot_join_receipts SET turn_id='other-t'",
		"UPDATE api_bot_join_receipts SET session_id='other-s'",
		"UPDATE api_bot_join_receipts SET generation=2",
		"UPDATE api_bot_join_receipts SET revision=1",
	} {
		g := startupFixture(t, true)
		g.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('other-b','p','other','claude-api','fake',?)", t0)
		g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('other-r','b','stopped',?)", t0)
		g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,created_at) SELECT 'other-t',conversation_id,run_id,'web','completed',? FROM turns WHERE id='t'", t0)
		g.exec("INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,checkpoint_json,created_at,updated_at,expires_at,retired_at) SELECT 'other-s',bot_id,owner_run_id,owner_turn_id,generation,checkpoint_json,created_at,updated_at,expires_at,'retired' FROM api_bot_sessions WHERE id='s'")
		g.exec(mutation)
		rc := g.restart()
		before := g.ledger()
		if got := g.recover(rc); got.Fenced != 1 || g.ledger() != before || g.assistants() != "0" {
			t.Fatalf("%s: %+v", mutation, got)
		}
	}
}

func TestNewerActiveRunAndLiveRegistryOwnerAreRejectedWithoutCostMutation(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	g.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	g.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES('successor','b','running',?)", t0)
	rc := g.restart()
	before := g.ledger()
	if got := g.recover(rc); got.Fenced != 1 || g.scalar("SELECT state FROM runs WHERE id='successor'") != "running" || g.ledger() != before {
		t.Fatalf("%+v", got)
	}

	g = startupFixture(t, true)
	rc = g.restart()
	before = g.ledger()
	g.install(RunSpec{Key: FullKey{BotID: "b", RunID: "r", TurnID: "t"}})
	if got := g.recover(rc); got.Unresolved != 1 || g.ledger() != before || !g.noCursor() {
		t.Fatalf("%+v", got)
	}
}

func TestReadyAppOrProviderDependenciesForbidStartupRestore(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	rc := g.restart()
	ready := g.recovery(true)
	if _, err := ready.RecoverPage(context.Background(), nil, 64, true); RecoveryCode(err) != string(ErrRecoveryNotStartup) {
		t.Fatalf("%v", err)
	}
	g.rt.SetDependenciesInstalled(true)
	before := g.ledger()
	if _, err := g.rt.StartupGuard(context.Background(), rc.StartupReady, startupID); err != StartupNotStartup {
		t.Fatalf("%v", err)
	}
	if _, err := rc.RecoverPage(context.Background(), nil, 64, true); RecoveryCode(err) != string(ErrRecoveryNotStartup) {
		t.Fatalf("%v", err)
	}
	if g.ledger() != before {
		t.Fatal("ledger")
	}
}

func TestCursorCASDoesNotOverwriteANewerCacheOrPublishAfterStartup(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, false)
	rc := g.restart()
	newer := startupID
	newer.TurnID = "newer-turn"
	rc.Hooks.BeforeCursorCAS = func(string) { g.rt.PutSessionCursor(SessionCursor{Identity: newer, Revision: 7}) }
	if got := g.recover(rc); got.Fenced != 1 {
		t.Fatalf("%+v", got)
	}
	if cur, ok := g.rt.SessionCursorOf("b"); !ok || cur.Identity != newer || cur.Revision != 7 {
		t.Fatalf("%+v", cur)
	}

	g = startupFixture(t, false)
	rc = g.restart()
	ready := false
	rc.StartupReady = func() bool { return ready }
	rc.Hooks.BeforeCursorCAS = func(string) { ready = true }
	if got := g.recover(rc); got.Fenced != 1 || !g.noCursor() {
		t.Fatalf("%+v", got)
	}
}

func TestPageBoundsKeysetAndReadErrorsAreNotSilentlyEmpty(t *testing.T) {
	t.Parallel()
	g, raw := startupRawFixture(t, true)
	rc := g.restart()
	for _, limit := range []int{0, 65} {
		if _, err := rc.RecoverPage(context.Background(), nil, limit, true); RecoveryCode(err) != string(ErrRecoveryBounds) {
			t.Fatalf("limit %d: %v", limit, err)
		}
	}
	for _, turn := range []string{"page-b", "page-c"} {
		g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,created_at) SELECT ?,conversation_id,run_id,'web','completed',created_at FROM turns WHERE id='t'", turn)
		g.exec("INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,created_at) SELECT session_id,bot_id,run_id,?,generation,revision,outcome,final_text,created_at FROM api_bot_join_receipts WHERE turn_id='t'", turn)
	}
	ctx := context.Background()
	first, err := core.StartupPageOf(ctx, g.store, nil, 1)
	if err != nil || len(first.Rows) != 1 || first.Next == nil {
		t.Fatalf("%+v %v", first, err)
	}
	firstID := first.Rows[0].Item.Identity.TurnID
	g.exec("DELETE FROM api_bot_join_receipts WHERE turn_id=?", firstID)
	second, err := core.StartupPageOf(ctx, g.store, first.Next, 2)
	if err != nil || len(second.Rows) != 2 {
		t.Fatalf("%+v %v", second, err)
	}
	for _, row := range second.Rows {
		if row.Item.Identity.TurnID == firstID {
			t.Fatal("keyset repeated a deleted row")
		}
	}
	end, err := core.StartupPageOf(ctx, g.store, second.Next, 2)
	if err != nil || len(end.Rows) != 0 {
		t.Fatalf("%+v %v", end, err)
	}
	rawExec(t, raw, "ALTER TABLE api_bot_join_receipts RENAME TO unreadable_receipts")
	if _, err := rc.RecoverPage(ctx, nil, 64, true); RecoveryCode(err) != string(ErrRecoveryStorage) {
		t.Fatalf("%v", err)
	}
}

func TestMalformedOversizedCheckpointAndUnreadableSessionAreFailClosed(t *testing.T) {
	t.Parallel()
	for _, rawCP := range []string{"not-json", strings.Repeat("x", db.MaxCheckpointBytes+1)} {
		g, raw := startupRawFixture(t, true)
		if _, err := raw.Exec("UPDATE api_bot_sessions SET checkpoint_json=?", rawCP); err != nil {
			t.Fatal(err)
		}
		rc := g.restart()
		before := g.ledger()
		if got := g.recover(rc); got.Unresolved != 1 || g.ledger() != before {
			t.Fatalf("len %d: %+v", len(rawCP), got)
		}
	}
	g, raw := startupRawFixture(t, true)
	rc := g.restart()
	rawExec(t, raw, "ALTER TABLE api_bot_sessions RENAME TO unreadable_sessions")
	if _, err := rc.RecoverPage(context.Background(), nil, 64, true); RecoveryCode(err) != string(ErrRecoveryStorage) {
		t.Fatalf("%v", err)
	}
}

func TestPrivateStateStaysOutAndNonreservedLedgerIsUnchanged(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	for _, a := range []struct {
		ordinal int
		state   string
		cost    any
	}{{1, "recorded", int64(9)}, {2, "failed", int64(0)}, {3, "unknown", nil}} {
		g.exec("INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,estimated_microusd,pricing_version,created_at) VALUES(?,'s','b','r','t',1,?,'extra-hash','standard',?,999,?,'unchanged',?)", "extra-"+string(rune('0'+a.ordinal)), a.ordinal, a.state, a.cost, t0)
	}
	rc := g.restart()
	query := "SELECT group_concat(row, '|') FROM (SELECT json_object('id',id,'session_id',session_id,'bot_id',bot_id,'run_id',run_id,'turn_id',turn_id,'generation',generation,'ordinal',ordinal,'request_hash',request_hash,'requested_speed',requested_speed,'actual_speed',actual_speed,'state',state,'usage_json',usage_json,'reserved_microusd',reserved_microusd,'estimated_microusd',estimated_microusd,'pricing_version',pricing_version,'created_at',created_at,'finished_at',finished_at) AS row FROM api_bot_attempts WHERE ordinal>0 ORDER BY id)"
	before := g.scalar(query)
	g.recover(rc)
	if after := g.scalar(query); after != before {
		t.Fatalf("before %s\nafter %s", before, after)
	}
	if got := g.scalar("SELECT final_text FROM api_bot_join_receipts"); got != startupFinalText {
		t.Fatalf("%q", got)
	}
	if got := g.scalar("SELECT group_concat(content) FROM messages WHERE turn_id='t'"); strings.Contains(got, "PRIVATE_") {
		t.Fatalf("private state leaked into messages: %q", got)
	}
}

func TestCompletedToolHistoryIsPreservedWithoutReplayingTools(t *testing.T) {
	t.Parallel()
	g := startupFixture(t, true)
	original := `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"finished","name":"bash","input":{"command":"fixture only"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"finished","content":"PRIVATE_TOOL_OUTPUT","is_error":false}]}],"responses":[{"id":"tool-response","model":"claude-opus-5-5","content":[{"type":"tool_use","id":"finished","name":"bash","input":{"command":"fixture only"}}],"stop_reason":"tool_use","usage":{}}],"api_pending":false,"tool_pending":null,"completed_tool_ids":["finished"]}`
	g.exec("UPDATE api_bot_sessions SET checkpoint_json=?", original)
	rc := g.restart()
	if got := g.recover(rc); got.Applied != 1 || got.Restored != 1 {
		t.Fatalf("%+v", got)
	}
	if got := g.scalar("SELECT checkpoint_json FROM api_bot_sessions"); got != original {
		t.Fatalf("checkpoint rewritten: %s", got)
	}
}

func TestFailedOwnerSettlesAPIPendingButNeverToolPendingOrALiveOwner(t *testing.T) {
	t.Parallel()
	g, raw := startupRawFixture(t, false)
	revision := g.scalar("SELECT revision FROM api_bot_sessions WHERE id='s'")
	rawExec(t, raw, "DROP TRIGGER turns_status_transition")
	set := func(status string, apiPending bool, tool string) {
		g.exec("UPDATE turns SET status=? WHERE id='t'", status)
		tp := "null"
		if tool != "" {
			tp = `"` + tool + `"`
		}
		ap := "false"
		if apiPending {
			ap = "true"
		}
		g.exec("UPDATE api_bot_sessions SET checkpoint_json=? WHERE id='s'", `{"messages":[{"role":"user","content":"prompt"}],"responses":[],"api_pending":`+ap+`,"tool_pending":`+tp+`,"completed_tool_ids":[]}`)
	}
	rev, err := strconv.ParseInt(revision, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	check := func() StartupCheckpoint {
		var got StartupCheckpoint
		if err := g.store.Read(func(q db.CoreConn) error {
			var err error
			got, err = startupCheckpointOn(context.Background(), q, startupID, rev)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, c := range []struct {
		status     string
		apiPending bool
		tool       string
		want       StartupCheckpoint
	}{
		{"failed", true, "", CheckpointSafe},
		{"failed", false, "toolu_1", CheckpointUnresolved},
		{"failed", true, "toolu_1", CheckpointUnresolved},
		{"in_flight", true, "", CheckpointUnresolved},
		{"completed", true, "", CheckpointUnresolved},
		{"completed", false, "", CheckpointSafe},
	} {
		set(c.status, c.apiPending, c.tool)
		if got := check(); got != c.want {
			t.Fatalf("%+v: got %v", c, got)
		}
	}
}

func TestRestoreDoesNotNestPoolTransactionsAndWorksWithOneConnection(t *testing.T) {
	t.Parallel()
	g, _ := startupFixtureOn(t, true, true)
	rc := g.restart()
	done := make(chan RecoveryCounts, 1)
	go func() {
		page, err := rc.RecoverPage(context.Background(), nil, 64, true)
		if err != nil {
			t.Error(RecoveryCode(err))
		}
		done <- page.Counts
	}()
	select {
	case got := <-done:
		if got.Restored != 1 {
			t.Fatalf("%+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("recovery deadlocked on a single connection")
	}
}
