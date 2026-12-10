package store

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var spaces = regexp.MustCompile(`\s+`)

func collapse(s string) string {
	return strings.TrimSpace(spaces.ReplaceAllString(s, " "))
}

func readRust(t *testing.T, rel string) string {
	t.Helper()
	src, err := os.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	return collapse(string(src))
}

func rustConcat(t *testing.T, src, name string) string {
	t.Helper()
	head := "pub const " + name + ": &str = concat!("
	i := strings.Index(src, head)
	if i < 0 {
		t.Fatalf("%s not found in Rust source", name)
	}
	body := src[i+len(head):]
	end := strings.Index(body, "\");\n")
	if end < 0 {
		t.Fatalf("%s: end of concat! not found", name)
	}
	body = body[:end+1]
	tok := regexp.MustCompile(`"((?:[^"\\]|\\.)*)"|crate::config::api_kinds_sql!\(\)`)
	var b strings.Builder
	for _, m := range tok.FindAllStringSubmatch(body, -1) {
		if m[0] == "crate::config::api_kinds_sql!()" {
			b.WriteString(apiKindsSQL)
			continue
		}
		b.WriteString(m[1])
	}
	return b.String()
}

func TestApprovalLeaseSQLMatchesTheRustStoreVerbatim(t *testing.T) {
	t.Parallel()
	rust := readRust(t, "../../../../crates/am-supervisor/src/supervisor/store.rs")
	for name, stmt := range map[string]string{
		"selectApprovalByID":      selectApprovalByID,
		"selectApprovalByRequest": selectApprovalByRequest,
		"selectApprovalPrincipal": selectApprovalPrincipal,
		"selectSupersedeTarget":   selectSupersedeTarget,
		"supersedeApproval":       supersedeApproval,
		"insertApprovalNote":      insertApprovalNote,
		"handleApprovalInbox":     handleApprovalInbox,
		"insertApprovalRow":       insertApprovalRow,
		"insertApprovalPrincipal": insertApprovalPrincipal,
		"decideApprovalFromSQL":   decideApprovalFromSQL,
		"oldestLiveWindowSQL":     oldestLiveWindowSQL,
		"selectLease":             selectLease,
		"insertLeaseIfMissing":    insertLeaseIfMissing,
		"staleLeaseApproval":      staleLeaseApproval,
		"acquireLeaseSQL":         acquireLeaseSQL,
		"releaseLeaseSQL":         releaseLeaseSQL,
		"forceReleaseLeaseSQL":    forceReleaseLeaseSQL,
		"clearRestartHoldsSQL":    clearRestartHoldsSQL,
		"selectLeaseToken":        selectLeaseToken,
		"renewLeaseSQL":           renewLeaseSQL,
	} {
		if !strings.Contains(rust, collapse(stmt)) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
}

func TestDeliveryCriticalPredicateMatchesTheRustConcat(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/store.rs")
	if err != nil {
		t.Fatal(err)
	}
	want := collapse(rustConcat(t, string(src), "DELIVERY_CRITICAL_PREDICATE"))
	if got := collapse(deliveryCriticalPredicate); got != want {
		t.Errorf("delivery-critical predicate drifted from the Rust concat!\n got: %s\nwant: %s", got, want)
	}
}

func TestDueForSQLMatchesTheRustFormatString(t *testing.T) {
	t.Parallel()
	rust := readRust(t, "../../../../crates/am-supervisor/src/supervisor/roles.rs")
	if !strings.Contains(rust, collapse(dueForTemplate)) {
		t.Errorf("due_for template is not in roles.rs verbatim:\n%s", dueForTemplate)
	}
	for _, arm := range []string{
		"{OWNER}='patrol'",
		"notify_attempts < ?1",
		"{OWNER} IN ('patrol','responder')",
		"({OWNER}='responder' OR notify_attempts < ?1)",
		"{OWNER}='responder'",
		"?1 = ?1",
	} {
		if !strings.Contains(rust, arm) {
			t.Errorf("roles.rs no longer has the match arm literal %q", arm)
		}
	}
	patrolLive := dueForSQL(RolePatrol, true)
	patrolNoResp := dueForSQL(RolePatrol, false)
	resp := dueForSQL(RoleResponder, true)
	for _, want := range []struct{ sql, frag string }{
		{patrolLive, ownerExpr + "='patrol'"},
		{patrolLive, "notify_attempts < ?1"},
		{patrolNoResp, ownerExpr + " IN ('patrol','responder')"},
		{patrolNoResp, "(" + ownerExpr + "='responder' OR notify_attempts < ?1)"},
		{resp, ownerExpr + "='responder'"},
		{resp, "?1 = ?1"},
	} {
		if !strings.Contains(want.sql, want.frag) {
			t.Errorf("generated due_for SQL lacks %q", want.frag)
		}
	}
}

func TestOwnerExprIsTheRustOwner(t *testing.T) {
	t.Parallel()
	if ownerExpr != "COALESCE(claimed_by, role)" {
		t.Fatal(ownerExpr)
	}
}

func TestCreateApprovalThenSameRequestIsIdempotent(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	rid := "req-1"
	req := ApprovalRequest{Requester: "bot-a", Purpose: "rebuild", Scope: "main", RequestID: &rid, RequestReason: strPtr("  why  ")}
	first, err := CreateApproval(ctx, s, req, true)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Created || first.Approval.Status != "pending" {
		t.Fatalf("first create: %+v", first)
	}
	if first.Approval.RequestReason == nil || *first.Approval.RequestReason != "why" {
		t.Fatalf("request reason not trimmed: %v", first.Approval.RequestReason)
	}
	again, err := CreateApproval(ctx, s, req, true)
	if err != nil {
		t.Fatal(err)
	}
	if again.Created || again.Approval.ID != first.Approval.ID {
		t.Fatalf("same request id should return the existing row: %+v", again)
	}
	other := req
	other.Scope = "other"
	_, err = CreateApproval(ctx, s, other, true)
	var mm *ApprovalRequestMismatch
	if err == nil || !strings.Contains(err.Error(), "scope") || !asMismatch(err, &mm) {
		t.Fatalf("scope mismatch not refused: %v", err)
	}
}

func asMismatch(err error, out **ApprovalRequestMismatch) bool {
	m, ok := err.(*ApprovalRequestMismatch)
	if ok {
		*out = m
	}
	return ok
}

func TestAutoSupersedeMovesTheWaitAndEmitsAuditNote(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	a, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "bot-a", Purpose: "restart", Scope: "x"}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "bot-a", Purpose: "restart", Scope: "x"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if b.Superseded == nil || *b.Superseded != a.Approval.ID {
		t.Fatalf("expected auto-supersede of %s, got %v", a.Approval.ID, b.Superseded)
	}
	old, err := ApprovalByID(ctx, s, a.Approval.ID)
	if err != nil || old == nil || old.Status != "superseded" {
		t.Fatalf("old approval: %+v err=%v", old, err)
	}
}

func TestDecideApprovalFromRefusesAStaleFromStatus(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	a, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "bot-a", Purpose: "rebuild", Scope: "x"}, true)
	if err != nil {
		t.Fatal(err)
	}
	d, err := DecideApprovalFrom(ctx, s, a.Approval.ID, "pending", "approved", "user", nil, nil)
	if err != nil || d == nil || d.Approval.Status != "approved" || d.NoteID == "" {
		t.Fatalf("approve: %+v err=%v", d, err)
	}
	gone, err := DecideApprovalFrom(ctx, s, a.Approval.ID, "pending", "denied", "user", nil, nil)
	if err != nil || gone != nil {
		t.Fatalf("second decide from pending must be a no-op: %+v err=%v", gone, err)
	}
	if r := d.Approval.Refusal(db.Now(), "rebuild", nil); r != "" {
		t.Fatalf("approved and unexpired should be usable, got %q", r)
	}
	if r := d.Approval.Refusal(db.Now(), "restart", nil); r != "approval_purpose_mismatch" {
		t.Fatalf("purpose mismatch: %q", r)
	}
}

func TestLeaseAcquireHoldsReleasesAndRefusesASecondOwner(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	l, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: "daemon-restart", Owner: "alpha", ExpiresAt: db.IsoIn(300), Detail: map[string]any{"k": "v"}})
	if err != nil || l == nil {
		t.Fatalf("acquire: %+v err=%v", l, err)
	}
	if !l.HeldAt(db.Now()) || l.Fence != 1 || l.Owner == nil || *l.Owner != "alpha" {
		t.Fatalf("lease not held as expected: %+v", l)
	}
	tok, err := LeaseToken(ctx, s, "daemon-restart")
	if err != nil || tok == nil || len(*tok) != 32 {
		t.Fatalf("token: %v err=%v", tok, err)
	}
	second, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: "daemon-restart", Owner: "beta", ExpiresAt: db.IsoIn(300)})
	if err != nil || second != nil {
		t.Fatalf("second owner must be refused while held: %+v err=%v", second, err)
	}
	ok, err := RenewLease(ctx, s, "daemon-restart", "alpha", 1, db.IsoIn(600))
	if err != nil || !ok {
		t.Fatalf("renew: %v err=%v", ok, err)
	}
	ok, err = ReleaseLease(ctx, s, "daemon-restart", "alpha", 1)
	if err != nil || !ok {
		t.Fatalf("release: %v err=%v", ok, err)
	}
	again, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: "daemon-restart", Owner: "beta", ExpiresAt: db.IsoIn(300)})
	if err != nil || again == nil || again.Fence != 2 {
		t.Fatalf("re-acquire after release: %+v err=%v", again, err)
	}
}

func TestClearRestartHoldsAndDueForRunOnAFreshStore(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	n, err := ClearRestartHolds(ctx, s)
	if err != nil || n != 0 {
		t.Fatalf("clear on empty: %d err=%v", n, err)
	}
	for _, role := range []Role{RolePatrol, RoleResponder} {
		for _, configured := range []bool{true, false} {
			if _, err := PatrolDueFor(ctx, s, role, configured, db.Now(), 3); err != nil {
				t.Fatalf("due_for(%v,%v): %v", role, configured, err)
			}
		}
	}
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, deliveryCriticalAnywhereSQL())
		if err != nil {
			return err
		}
		return rows.Close()
	}); err != nil {
		t.Fatalf("delivery-critical anywhere SQL invalid: %v", err)
	}
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, deliveryCriticalExceptSQL(), "bot-a")
		if err != nil {
			return err
		}
		return rows.Close()
	}); err != nil {
		t.Fatalf("delivery-critical except SQL invalid: %v", err)
	}
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, deliveryCriticalForBotSQL(), "bot-a")
		if err != nil {
			return err
		}
		return rows.Close()
	}); err != nil {
		t.Fatalf("delivery-critical for-bot SQL invalid: %v", err)
	}
}

func execStore(t *testing.T, s *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := s.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func inboxState(t *testing.T, s *db.CoreStore, key string) string {
	t.Helper()
	var state string
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT state FROM supervisor_inbox WHERE event_key=?", key)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestASupersedingRequestKeepsTheOriginalWaitForTheStallClock(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	first, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "kick", Purpose: "rebuild", Scope: "s", TargetCommit: strPtr("c1")}, false)
	if err != nil {
		t.Fatal(err)
	}
	execStore(t, s, "UPDATE supervisor_approvals SET created_at=?, wait_since=? WHERE id=?", db.IsoIn(-7200), db.IsoIn(-7200), first.Approval.ID)
	second, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "kick", Purpose: "rebuild", Scope: "s", TargetCommit: strPtr("c2")}, false)
	if err != nil {
		t.Fatal(err)
	}
	if second.Approval.WaitSince == nil {
		t.Fatal("the superseding request must carry the old wait forward")
	}
	if CmpTS(*second.Approval.WaitSince, db.IsoIn(-7100)) > 0 {
		t.Fatalf("wait_since %s restarted instead of carrying the original wait", *second.Approval.WaitSince)
	}
	if CmpTS(*second.Approval.WaitSince, db.IsoIn(-7300)) < 0 {
		t.Fatalf("wait_since %s is older than the original wait", *second.Approval.WaitSince)
	}
}

func TestReRequestingSupersedesAnExpiredPendingApproval(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	first, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "kick", Purpose: "rebuild", Scope: "s", TargetCommit: strPtr("c1")}, true)
	if err != nil {
		t.Fatal(err)
	}
	execStore(t, s, "UPDATE supervisor_approvals SET created_at=?, expires_at=? WHERE id=?", db.IsoIn(-1800-60), db.IsoIn(-10), first.Approval.ID)
	key := "approval:" + first.Approval.ID + ":requested"
	if state := inboxState(t, s, key); state != "pending" {
		t.Fatalf("first request's event should start pending, got %s", state)
	}
	second, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "kick", Purpose: "rebuild", Scope: "s", TargetCommit: strPtr("c2")}, true)
	if err != nil {
		t.Fatal(err)
	}
	if second.Superseded == nil || *second.Superseded != first.Approval.ID {
		t.Fatalf("expired pending must be superseded, got %v", second.Superseded)
	}
	old, err := ApprovalByID(ctx, s, first.Approval.ID)
	if err != nil || old == nil || old.Status != "superseded" {
		t.Fatalf("old status: %+v err=%v", old, err)
	}
	if second.Approval.WaitSince != nil {
		t.Fatalf("an expired old request is not waiting; wait_since must stay nil, got %s", *second.Approval.WaitSince)
	}
	if state := inboxState(t, s, key); state != "handled" {
		t.Fatalf("superseded request's approval_requested must be handled, got %s", state)
	}
}

func TestLiveBotsSQLMatchesTheRustDBVerbatim(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-base/src/db.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(collapse(string(src)), collapse(selectLiveBots)) {
		t.Errorf("selectLiveBots is not the am-base live_bots text verbatim: %s", selectLiveBots)
	}
}
