package maint

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func approvalEvent(t *testing.T, s *db.CoreStore, key string, ageSecs int64) string {
	t.Helper()
	id, _, err := supervisorinbox.PushInbox(context.Background(), s, key, "approval_requested", nil, nil, nil, map[string]any{"id": key})
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "UPDATE supervisor_inbox SET role='responder', wake=1, created_at=? WHERE id=?", db.IsoIn(-ageSecs), id)
	return id
}

func payloadOf(t *testing.T, s *db.CoreStore, id string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(scalarString(t, s, "SELECT payload_json FROM supervisor_inbox WHERE id=?", id)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func insertApproval(t *testing.T, s *db.CoreStore, id, status, expiresAt, decidedAt string) {
	t.Helper()
	execSQL(t, s, `INSERT INTO supervisor_approvals (id, supervisor_id, requester, purpose, scope, status, created_at, updated_at, expires_at, decided_at)
		VALUES (?, 'AGM', 'kick', 'rebuild', 's', ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''))`,
		id, status, db.Now(), db.Now(), expiresAt, decidedAt)
}

func pendingApproval(t *testing.T, s *db.CoreStore, id, expiresAt string) string {
	t.Helper()
	insertApproval(t, s, id, "pending", expiresAt, "")
	return id
}

func TestOnlyAnUnavailableResponderAndAFiveMinuteWaitMoveAnApproval(t *testing.T) {
	if !ShouldReassign(300, "responder", "needs_login") {
		t.Fatal("滿 5 分鐘＋不可用 → 改派")
	}
	if !ShouldReassign(9000, "responder", "waiting_quota") {
		t.Fatal("撞限也算不可用")
	}
	if ShouldReassign(299, "responder", "needs_login") {
		t.Fatal("還沒滿 5 分鐘不動")
	}
	if ShouldReassign(9000, "responder", "") {
		t.Fatal("可用／讀不到都不動")
	}
	if ShouldReassign(9000, "patrol", "needs_login") {
		t.Fatal("已經在巡檢手上的不再動")
	}
}

func TestTheResponderUnavailableContractIsTheOneRoleStatePublishes(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	if got := ResponderUnavailable(ctx, s, nil); got != "" {
		t.Fatalf("沒建立協調者: %q", got)
	}
	seedBot(t, s, "resp")
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "resp", "p", "/tmp"); err != nil {
		t.Fatal(err)
	}
	if got := ResponderUnavailable(ctx, s, nil); got != "no_run" {
		t.Fatalf("登記了卻沒有 run: %q", got)
	}
	execSQL(t, s, `INSERT INTO runs (id,bot_id,state,agent_status,workspace_id,pane_id,agent_name,herdr_session,pane_typed,started_at)
		VALUES ('r1','resp','running','idle','ws','pane-r','AGM-responder','test',1,?)`, db.Now())
	if got := ResponderUnavailable(ctx, s, nil); got != "" {
		t.Fatalf("有 run 就當可用: %q", got)
	}
	for _, want := range []string{"needs_login", "waiting_quota"} {
		if err := store.SetRoleStatus(ctx, s, store.RoleResponder, want, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got := ResponderUnavailable(ctx, s, nil); got != want {
			t.Fatalf("status=%s: %q", want, got)
		}
	}
	if err := store.SetRoleStatus(ctx, s, store.RoleResponder, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := ResponderUnavailable(ctx, s, nil); got != "" {
		t.Fatalf("空狀態: %q", got)
	}
	execSQL(t, s, "UPDATE bots SET deleted_at=? WHERE id='resp'", db.Now())
	if got := ResponderUnavailable(ctx, s, nil); got != "no_run" {
		t.Fatalf("軟刪但 run 還在 running: %q", got)
	}
	execSQL(t, s, "UPDATE runs SET state='stopped' WHERE id='r1'")
	if got := ResponderUnavailable(ctx, s, nil); got != "no_run" {
		t.Fatalf("登記過但沒有在跑的 run: %q", got)
	}
}

func TestAnUnavailableResponderHandsItsStaleApprovalsToPatrol(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	old := approvalEvent(t, s, "approval:a-old:requested", 600)
	fresh := approvalEvent(t, s, "approval:a-fresh:requested", 60)

	moved, err := ReassignStaleApprovals(ctx, s, "needs_login", nil)
	if err != nil || moved != 1 {
		t.Fatalf("只動等超過 5 分鐘的那則: moved=%d err=%v", moved, err)
	}
	if got := ownerOf(t, s, old); got != "patrol" {
		t.Fatalf("old owner=%s", got)
	}
	if got := ownerOf(t, s, fresh); got != "responder" {
		t.Fatalf("剛進來的留在協調者手上: %s", got)
	}
	p := payloadOf(t, s, old)
	if p["reassigned_from"] != "responder" || p["reassigned_reason"] != "needs_login" {
		t.Fatalf("payload: %v", p)
	}
	if s, _ := p["reassigned_at"].(string); s == "" {
		t.Fatalf("reassigned_at missing: %v", p)
	}
	if got := scalarString(t, s, "SELECT wake FROM supervisor_inbox WHERE id=?", old); got != "1" {
		t.Fatalf("wake=%s", got)
	}
}

func TestReassignedApprovalStoresExactInboxIntegers(t *testing.T) {
	s := shadowStore(t, "")
	approval := pendingApproval(t, s, "fixture", "")
	id := approvalEvent(t, s, "approval:"+approval+":requested", 600)
	const want = `[24644474,9007199254740993]`
	execSQL(t, s, "UPDATE supervisor_inbox SET payload_json=? WHERE id=?",
		`{"approval_id":"fixture","counts":`+want+`}`, id)

	if moved, err := ReassignStaleApprovals(t.Context(), s, "needs_login", nil); err != nil || moved != 1 {
		t.Fatalf("reassign: moved=%d err=%v", moved, err)
	}
	raw := scalarString(t, s, "SELECT payload_json FROM supervisor_inbox WHERE id=?", id)
	var payload struct {
		Counts json.RawMessage `json:"counts"`
		ToRole string          `json:"to_role"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ToRole != "patrol" || string(payload.Counts) != want {
		t.Fatalf("stored payload = %s, want to_role=patrol and counts=%s", raw, want)
	}
}

func TestTheFiveMinuteLineIsExactOnThePathThatActuallyRuns(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	under := approvalEvent(t, s, "approval:a-299:requested", ReassignAfterSecs-1)
	if moved, _ := ReassignStaleApprovals(ctx, s, "needs_login", nil); moved != 0 {
		t.Fatalf("299 秒還不動: %d", moved)
	}
	if got := ownerOf(t, s, under); got != "responder" {
		t.Fatalf("owner=%s", got)
	}
	exact := approvalEvent(t, s, "approval:a-300:requested", ReassignAfterSecs)
	if moved, _ := ReassignStaleApprovals(ctx, s, "needs_login", nil); moved != 1 {
		t.Fatalf("滿 300 秒就動: %d", moved)
	}
	if got := ownerOf(t, s, exact); got != "patrol" {
		t.Fatalf("owner=%s", got)
	}
	if got := ownerOf(t, s, under); got != "responder" {
		t.Fatalf("owner=%s", got)
	}
}

func TestARecoveredResponderDoesNotTakeTheApprovalBack(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	id := approvalEvent(t, s, "approval:a1:requested", 600)
	if _, err := ReassignStaleApprovals(ctx, s, "needs_login", nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if moved, _ := ReassignStaleApprovals(ctx, s, "", nil); moved != 0 {
			t.Fatalf("moved=%d", moved)
		}
		if _, err := health.Classify(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if got := ownerOf(t, s, id); got != "patrol" {
		t.Fatalf("恢復之後不能搶回去: %s", got)
	}
}

func TestNothingMovesWhileTheResponderIsFineOrUnknown(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	id := approvalEvent(t, s, "approval:a1:requested", 9000)
	if moved, _ := ReassignStaleApprovals(ctx, s, "", nil); moved != 0 {
		t.Fatalf("moved=%d", moved)
	}
	if got := ownerOf(t, s, id); got != "responder" {
		t.Fatalf("owner=%s", got)
	}
}

func TestOnlyApprovalsAreReassigned(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	var ids []string
	for _, kind := range []string{"bot_request", "mission_question", "mission_created"} {
		id, _, err := supervisorinbox.PushInbox(ctx, s, "k-"+kind, kind, nil, nil, nil, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		execSQL(t, s, "UPDATE supervisor_inbox SET role='responder', wake=1, created_at=? WHERE id=?", db.IsoIn(-9000), id)
		ids = append(ids, id)
	}
	if moved, _ := ReassignStaleApprovals(ctx, s, "needs_login", nil); moved != 0 {
		t.Fatalf("moved=%d", moved)
	}
	for _, id := range ids {
		if got := ownerOf(t, s, id); got != "responder" {
			t.Fatalf("%s 不該被改派: %s", id, got)
		}
	}
}

func TestTheRespondersFailedAttemptsDoNotCountAgainstPatrol(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	id := approvalEvent(t, s, "approval:a1:requested", 600)
	execSQL(t, s, "UPDATE supervisor_inbox SET notify_attempts=5, notify_error='x', delivered_at=?, state='delivered', notify_turn_id='t1' WHERE id=?", db.Now(), id)
	if moved, _ := ReassignStaleApprovals(ctx, s, "no_run", nil); moved != 1 {
		t.Fatalf("moved=%d", moved)
	}
	if got := scalarString(t, s, "SELECT notify_attempts || '|' || state || '|' || IFNULL(notify_turn_id,'') FROM supervisor_inbox WHERE id=?", id); got != "0|pending|" {
		t.Fatalf("attempts/state/turn=%s", got)
	}
}

func TestReassigningTwiceIsANoOp(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	approvalEvent(t, s, "approval:a1:requested", 600)
	if moved, _ := ReassignStaleApprovals(ctx, s, "needs_login", nil); moved != 1 {
		t.Fatalf("moved=%d", moved)
	}
	if moved, _ := ReassignStaleApprovals(ctx, s, "needs_login", nil); moved != 0 {
		t.Fatalf("第二拍不再動它: %d", moved)
	}
}

func TestAnExpiredApprovalsEventIsClosedInsteadOfReassigned(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	expired := pendingApproval(t, s, "a-expired", db.IsoIn(-10))
	live := pendingApproval(t, s, "a-live", db.IsoIn(3600))
	dead := approvalEvent(t, s, "approval:expired:requested", 600)
	execSQL(t, s, "UPDATE supervisor_inbox SET payload_json=? WHERE id=?", `{"approval_id":"`+expired+`"}`, dead)
	alive := approvalEvent(t, s, "approval:live:requested", 600)
	execSQL(t, s, "UPDATE supervisor_inbox SET payload_json=? WHERE id=?", `{"approval_id":"`+live+`"}`, alive)

	if moved, _ := ReassignStaleApprovals(ctx, s, "needs_login", nil); moved != 1 {
		t.Fatalf("只改派還需要裁示的那則: %d", moved)
	}
	if got := scalarString(t, s, "SELECT state FROM supervisor_inbox WHERE id=?", dead); got != "handled" {
		t.Fatalf("state=%s", got)
	}
	if got := ownerOf(t, s, dead); got != "responder" {
		t.Fatalf("過期的沒有被改派: %s", got)
	}
	if got := ownerOf(t, s, alive); got != "patrol" {
		t.Fatalf("owner=%s", got)
	}
}

func TestAnExpiredApprovalsEventIsClosedEvenWhenTheResponderIsFine(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	expired := pendingApproval(t, s, "req1-expired", db.IsoIn(-10))
	dead := approvalEvent(t, s, "approval:exp:requested", 600)
	execSQL(t, s, "UPDATE supervisor_inbox SET state='delivered', payload_json=? WHERE id=?", `{"approval_id":"`+expired+`"}`, dead)
	live := pendingApproval(t, s, "req2-live", db.IsoIn(3600))
	alive := approvalEvent(t, s, "approval:live:requested", 600)
	execSQL(t, s, "UPDATE supervisor_inbox SET state='delivered', payload_json=? WHERE id=?", `{"approval_id":"`+live+`"}`, alive)

	if moved, _ := ReassignStaleApprovals(ctx, s, "", nil); moved != 0 {
		t.Fatalf("moved=%d", moved)
	}
	if got := scalarString(t, s, "SELECT state || '|' || acked_by FROM supervisor_inbox WHERE id=?", dead); got != "handled|daemon" {
		t.Fatalf("dead=%s", got)
	}
	if got := scalarString(t, s, "SELECT state FROM supervisor_inbox WHERE id=?", alive); got != "delivered" {
		t.Fatalf("alive state=%s", got)
	}
	if got := ownerOf(t, s, alive); got != "responder" {
		t.Fatalf("alive owner=%s", got)
	}
}

func TestAReassignedEventIsClosedOnceItsApprovalIsDecided(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	apprv := pendingApproval(t, s, "req3-reassigned", "")
	ev, _, err := supervisorinbox.PushInbox(ctx, s, "approval:reassigned:requested", "approval_requested", nil, nil, nil, map[string]any{"approval_id": apprv})
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "UPDATE supervisor_inbox SET role='patrol', state='delivered', created_at=? WHERE id=?", db.IsoIn(-600), ev)
	execSQL(t, s, "UPDATE supervisor_approvals SET status='superseded' WHERE id=?", apprv)

	if moved, _ := ReassignStaleApprovals(ctx, s, "", nil); moved != 0 {
		t.Fatalf("moved=%d", moved)
	}
	if got := scalarString(t, s, "SELECT state || '|' || acked_by FROM supervisor_inbox WHERE id=?", ev); got != "handled|daemon" {
		t.Fatalf("event=%s", got)
	}
}

func TestEmitsSupervisorChangedOnlyWhenSomethingMovedWhileTheResponderIsDown(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	approvalEvent(t, s, "approval:a1:requested", 600)
	var got []string
	emit := func(event string, payload map[string]any) {
		got = append(got, event+"|"+payload["reason"].(string))
	}
	if _, err := ReassignStaleApprovals(ctx, s, "needs_login", emit); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "supervisor_changed|needs_login" {
		t.Fatalf("emit=%v", got)
	}
	if _, err := ReassignStaleApprovals(ctx, s, "needs_login", emit); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("第二拍不該再 emit: %v", got)
	}
}

func TestReassignSQLMatchesTheRustFailoverVerbatim(t *testing.T) {
	failover := readRustSource(t, "../../../../crates/am-supervisor/src/supervisor/failover.rs")
	store := readRustSource(t, "../../../../crates/am-supervisor/src/supervisor/store.rs")
	checks := map[string]struct {
		src, sql string
	}{
		"open events":    {failover, sqlOpenApprovalEvents},
		"approval by id": {store, sqlApprovalByID},
		"close settled":  {failover, sqlCloseSettledEvent},
		"reassign one":   {failover, sqlReassignOne},
	}
	for name, c := range checks {
		if !strings.Contains(c.src, c.sql) {
			t.Errorf("%s does not match the Rust statement verbatim: %s", name, c.sql)
		}
	}
	if ownerExpr != "COALESCE(claimed_by, role)" {
		t.Errorf("owner expression drifted: %s", ownerExpr)
	}
}
