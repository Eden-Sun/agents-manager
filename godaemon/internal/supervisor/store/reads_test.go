package store

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func insertDecisionNote(t *testing.T, ctx context.Context, s *db.CoreStore, id, body, at string) {
	t.Helper()
	execT(t, ctx, s, `INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES (?,?,?,?,1,?)`, id, SupervisorID, "approval_decision", body, at)
}

func TestOldHandledLogEventsArePrunedButDedupeKeysAndOpenWorkStay(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	old, recent := db.IsoIn(-61*24*3600), db.IsoIn(-30*24*3600)
	for _, c := range []struct{ name, kind, state, updated string }{
		{"old_health", "health_changed", "handled", old},
		{"old_ops", "ops_alert", "handled", old},
		{"old_request", "bot_request", "handled", old},
		{"recent_request", "bot_request", "handled", recent},
		{"old_assignment", "assignment_completed", "handled", old},
		{"old_pending_request", "bot_request", "pending", old},
		{"old_delivered_ops", "ops_alert", "delivered", old},
		{"old_gave_up_request", "bot_request", "gave_up", old},
	} {
		id := push(t, ctx, s, "k:"+c.name, c.kind)
		execT(t, ctx, s, `UPDATE supervisor_inbox SET state=?, updated_at=? WHERE id=?`, c.state, c.updated, id)
	}
	baseline := push(t, ctx, s, "ops_alert:daemon:host_baseline:m4p", "ops_alert")
	execT(t, ctx, s, `UPDATE supervisor_inbox SET state='handled', updated_at=? WHERE id=?`, old, baseline)

	if n, err := PruneHandledEvents(ctx, s, PruneHandledAfterSecs); err != nil || n != 3 {
		t.Fatalf("prune = %d, %v; want old_health, old_ops, old_request", n, err)
	}
	var left []string
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT event_key FROM supervisor_inbox ORDER BY rowid`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			left = append(left, k)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"k:recent_request", "k:old_assignment", "k:old_pending_request", "k:old_delivered_ops", "k:old_gave_up_request", "ops_alert:daemon:host_baseline:m4p"}
	if !reflect.DeepEqual(left, want) {
		t.Fatalf("left = %v, want %v", left, want)
	}
	if n, err := PruneHandledEvents(ctx, s, PruneHandledAfterSecs); err != nil || n != 0 {
		t.Fatalf("second prune = %d, %v", n, err)
	}
	push(t, ctx, s, "k:old_request", "bot_request")
}

func TestAnAcknowledgementNeverGoesBackwards(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	id := push(t, ctx, s, "k1", "assignment_completed")
	if ok, err := AckInbox(ctx, s, id); err != nil || !ok {
		t.Fatalf("ack = %v, %v", ok, err)
	}
	if err := MarkDeliveredInbox(ctx, s, []string{id}, "turn-1", "ok"); err != nil {
		t.Fatal(err)
	}
	all, err := Inbox(ctx, s, 10)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range all {
		if e.ID == id {
			found = true
			if e.State != "handled" {
				t.Fatalf("the late delivery write must not un-ack it: %s", e.State)
			}
		}
	}
	if !found {
		t.Fatal("acked event missing from Inbox")
	}
	if n := count(t, func() (int64, error) { return OpenInboxCount(ctx, s) }); n != 0 {
		t.Fatalf("open inbox = %d", n)
	}
}

func TestInboxIsNewestFirstWithTheLimit(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	for i, k := range []string{"a", "b", "c"} {
		id := push(t, ctx, s, k, "ops_alert")
		execT(t, ctx, s, `UPDATE supervisor_inbox SET created_at=? WHERE id=?`, time.Date(2026, 12, 1, 0, 0, i, 0, time.UTC).Format(isoLayout), id)
	}
	got, err := Inbox(ctx, s, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].EventKey != "c" || got[1].EventKey != "b" {
		t.Fatalf("inbox = %+v", got)
	}
}

func TestDecisionsWrittenInTheSameMillisecondKeepTheirOrder(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	at := "2026-09-16T12:00:00.000Z"
	insertDecisionNote(t, ctx, s, "01ZZZZZZZZZZZZZZZZZZZZZZZZ", `{"approval_id":"ap","from":"pending","to":"approved"}`, at)
	insertDecisionNote(t, ctx, s, "01AAAAAAAAAAAAAAAAAAAAAAAA", `{"approval_id":"ap","from":"approved","to":"revoked"}`, at)
	history, err := ApprovalDecisions(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, d := range history["ap"] {
		order = append(order, d["to"].(string))
	}
	if !reflect.DeepEqual(order, []string{"approved", "revoked"}) {
		t.Fatalf("order = %v", order)
	}
}

func TestApprovalDecisionsForReturnsOnlyTheRequestedApprovals(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	insertDecisionNote(t, ctx, s, "01AAAAAAAAAAAAAAAAAAAAAAA1", `{"approval_id":"a","to":"approved"}`, "2026-09-16T12:00:00.000Z")
	insertDecisionNote(t, ctx, s, "01AAAAAAAAAAAAAAAAAAAAAAA2", `{"approval_id":"a","to":"revoked"}`, "2026-09-16T12:00:01.000Z")
	insertDecisionNote(t, ctx, s, "01AAAAAAAAAAAAAAAAAAAAAAA3", `{"approval_id":"b","to":"approved"}`, "2026-09-16T12:00:02.000Z")
	insertDecisionNote(t, ctx, s, "01AAAAAAAAAAAAAAAAAAAAAAA4", `not json {`, "2026-09-16T12:00:03.000Z")

	onlyA, err := ApprovalDecisionsFor(ctx, s, []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyA) != 1 {
		t.Fatalf("only the requested one: %v", onlyA)
	}
	var order []string
	for _, d := range onlyA["a"] {
		order = append(order, d["to"].(string))
		if _, ok := d["at"].(string); !ok {
			t.Fatalf("every entry carries at: %v", d)
		}
	}
	if !reflect.DeepEqual(order, []string{"approved", "revoked"}) {
		t.Fatalf("oldest first: %v", order)
	}
	all, err := ApprovalDecisions(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(onlyA["a"], all["a"]) || len(all) != 2 {
		t.Fatalf("matches the full-table version: %v vs %v", onlyA["a"], all)
	}
	for _, ids := range [][]string{nil, {"zzz"}} {
		got, err := ApprovalDecisionsFor(ctx, s, ids)
		if err != nil || len(got) != 0 {
			t.Fatalf("ApprovalDecisionsFor(%v) = %v, %v", ids, got, err)
		}
	}
}

func TestApprovalsAreNewestFirstAndLeasesAreByResource(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	mustGet(t, ctx, s)
	var ids []string
	for i, purpose := range []string{"rebuild", "restart", "deploy"} {
		out, err := CreateApproval(ctx, s, ApprovalRequest{Requester: "bot-a", Purpose: purpose, Scope: "x"}, false)
		if err != nil {
			t.Fatal(err)
		}
		execT(t, ctx, s, `UPDATE supervisor_approvals SET created_at=? WHERE id=?`, time.Date(2026, 12, 1, 0, 0, i, 0, time.UTC).Format(isoLayout), out.Approval.ID)
		ids = append(ids, out.Approval.ID)
	}
	got, err := Approvals(ctx, s, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != ids[2] || got[1].ID != ids[1] {
		t.Fatalf("approvals = %+v", got)
	}
	byReq, err := ApprovalByRequest(ctx, s, "missing")
	if err != nil || byReq != nil {
		t.Fatalf("ApprovalByRequest(missing) = %v, %v", byReq, err)
	}

	for _, r := range []string{"rebuild", "daemon-restart", "deploy"} {
		if _, err := AcquireLease(ctx, s, AcquireLeaseRequest{Resource: r, Owner: "alpha", ExpiresAt: db.IsoIn(300)}); err != nil {
			t.Fatal(err)
		}
	}
	leases, err := Leases(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range leases {
		names = append(names, l.Resource)
	}
	if !reflect.DeepEqual(names, []string{"daemon-restart", "deploy", "rebuild"}) {
		t.Fatalf("leases = %v", names)
	}
}

func TestDecisionStatusMapsEveryKnownDecision(t *testing.T) {
	for decision, want := range map[string]string{"accept": "completed", "fail": "failed", "cancel": "cancelled", "block": "blocked", "followup": "superseded"} {
		if got, ok := DecisionStatus(decision); !ok || got != want {
			t.Errorf("DecisionStatus(%q) = %q, %v", decision, got, ok)
		}
	}
	if _, ok := DecisionStatus("approve"); ok {
		t.Error("an unknown decision maps to nothing")
	}
}

func TestTheReadSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/store.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, stmt := range map[string]string{
		"inboxSQL":                inboxSQL,
		"openInboxSQL":            openInboxSQL,
		"ackInboxSQL":             ackInboxSQL,
		"approvalsSQL":            approvalsSQL,
		"leasesSQL":               leasesSQL,
		"approvalDecisionsSQL":    approvalDecisionsSQL,
		"approvalDecisionsForSQL": approvalDecisionsForSQL,
		"pruneHandledTemplate":    pruneHandledTemplate,
	} {
		if !strings.Contains(rust, stmt) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
	for _, want := range []string{
		`pub const PRUNE_HANDLED_AFTER_SECS: i64 = 60 * 24 * 3600;`,
		`pub const PRUNABLE_KINDS: [&str; 3] = ["health_changed", "ops_alert", "bot_request"];`,
	} {
		if !strings.Contains(rust, want) {
			t.Errorf("constant drifted from store.rs: %s", want)
		}
	}
	if PruneHandledAfterSecs != 60*24*3600 || PrunableKinds != [3]string{"health_changed", "ops_alert", "bot_request"} {
		t.Error("Go constants drifted")
	}
}
