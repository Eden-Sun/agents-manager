package store

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func TestControllerSQLMatchesTheRustStoreVerbatim(t *testing.T) {
	src := readRust(t, "../../../../crates/am-supervisor/src/supervisor/store.rs")
	for name, stmt := range map[string]string{
		"holdAssignment":      holdAssignment,
		"deferAssignment":     deferAssignment,
		"deferConflict":       deferConflict,
		"extendQuotaBlocked":  extendQuotaBlocked,
		"quotaBlockedAll":     quotaBlockedAll,
		"settledWithoutEvent": settledWithoutEvent,
		"deferNotify":         deferNotify,
		"giveUpInbox":         giveUpInbox,
		"deliveredInbox":      deliveredInbox,
	} {
		if !strings.Contains(src, collapse(stmt)) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
}

func assignmentCol(t *testing.T, s *db.CoreStore, id, col string) any {
	t.Helper()
	var v any
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT "+col+" FROM supervisor_assignments WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&v)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestHoldDeferAndDeferConflictTouchOnlyAQueuedRowAndTheirOwnCounters(t *testing.T) {
	s, ctx := shadow(t)
	rowWith(t, s, "q", "queued", 1)
	rowWith(t, s, "d", "delivered", 1)

	if err := DeferConflict(ctx, s, "q", "2099-01-01T00:00:00Z", "busy"); err != nil {
		t.Fatal(err)
	}
	since := assignmentCol(t, s, "q", "conflict_since")
	if since == nil || assignmentCol(t, s, "q", "busy_rounds").(int64) != 1 || assignmentCol(t, s, "q", "attempts").(int64) != 0 {
		t.Fatal("defer_conflict must count busy_rounds, start conflict_since, and leave attempts")
	}
	if err := DeferConflict(ctx, s, "q", "2099-01-01T00:00:00Z", "busy again"); err != nil {
		t.Fatal(err)
	}
	if assignmentCol(t, s, "q", "conflict_since") != since {
		t.Error("conflict_since is kept from the first 409")
	}

	if err := Defer(ctx, s, "q", "2099-01-02T00:00:00Z", "upstream"); err != nil {
		t.Fatal(err)
	}
	if assignmentCol(t, s, "q", "attempts").(int64) != 1 || assignmentCol(t, s, "q", "error") != "upstream" {
		t.Error("defer spends one attempt and records why")
	}

	if err := Hold(ctx, s, "q", "2099-01-03T00:00:00Z", "window"); err != nil {
		t.Fatal(err)
	}
	if assignmentCol(t, s, "q", "conflict_since") != nil || assignmentCol(t, s, "q", "attempts").(int64) != 1 || assignmentCol(t, s, "q", "next_attempt_at") != "2099-01-03T00:00:00Z" {
		t.Error("hold ends the streak and spends nothing")
	}

	for _, f := range []func() error{
		func() error { return Hold(ctx, s, "d", "x", "x") },
		func() error { return Defer(ctx, s, "d", "x", "x") },
		func() error { return DeferConflict(ctx, s, "d", "x", "x") },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	if assignmentCol(t, s, "d", "next_attempt_at") != nil || assignmentCol(t, s, "d", "error") != nil {
		t.Error("a delivered row is not touched")
	}
}

func TestExtendCountsARetryAndQuotaBlockedAllListsOldestFirst(t *testing.T) {
	s, ctx := shadow(t)
	rowWith(t, s, "b", "quota_blocked", 1)
	rowWith(t, s, "a", "quota_blocked", 1)
	rowWith(t, s, "q", "queued", 1)
	execStore(t, s, "UPDATE supervisor_assignments SET updated_at='2026-01-02' WHERE id='b'")
	execStore(t, s, "UPDATE supervisor_assignments SET updated_at='2026-01-01' WHERE id='a'")

	rows, err := QuotaBlockedAll(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if ids(rows) != "a,b," {
		t.Fatalf("got %s", ids(rows))
	}
	if err := ExtendQuotaBlocked(ctx, s, "a", "2099-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := ExtendQuotaBlocked(ctx, s, "q", "2099-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if assignmentCol(t, s, "a", "quota_retries").(int64) != 1 || assignmentCol(t, s, "a", "resume_at") != "2099-01-01T00:00:00Z" {
		t.Error("extend moves resume_at and counts the retry")
	}
	if assignmentCol(t, s, "q", "resume_at") != nil {
		t.Error("a queued row is not extended")
	}
}

func TestASettledAssignmentWithNoEventIsFoundByTheSweep(t *testing.T) {
	s, ctx := shadow(t)
	rowWith(t, s, "x", "awaiting_review", 1)
	execStore(t, s, "UPDATE supervisor_assignments SET turn_status='completed' WHERE id='x'")
	rows, err := SettledWithoutEvent(ctx, s, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].TurnStatus == nil || *rows[0].TurnStatus != "completed" {
		t.Fatalf("got %+v", rows)
	}
	id := "x"
	if _, _, err := supervisorinbox.PushInbox(ctx, s, "k", "assignment_completed", &id, nil, nil, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	rows, err = SettledWithoutEvent(ctx, s, 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("once queued it is not swept again: %v %v", rows, err)
	}
}

func inboxCol(t *testing.T, s *db.CoreStore, id, col string) any {
	t.Helper()
	var v any
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT "+col+" FROM supervisor_inbox WHERE id=?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&v)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestNotificationsAreRetriedABoundedNumberOfTimesAndNeverDropped(t *testing.T) {
	s, ctx := shadow(t)
	if _, err := GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	id, _, err := supervisorinbox.PushInbox(ctx, s, "k1", "assignment_completed", nil, nil, nil, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if err := DeferNotify(ctx, s, []string{id}, "2099-01-01T00:00:00Z", "delivery failed"); err != nil {
		t.Fatal(err)
	}
	if inboxCol(t, s, id, "notify_attempts").(int64) != 1 || inboxCol(t, s, id, "notify_next_at") != "2099-01-01T00:00:00Z" {
		t.Error("defer_notify counts and backs off")
	}
	if _, err := MarkRoleDelivered(ctx, s, []string{id}, RolePatrol, "turn-7", "unknown"); err != nil {
		t.Fatal(err)
	}
	got, err := DeliveredInbox(ctx, s)
	if err != nil || len(got) != 1 || got[0].ID != id {
		t.Fatalf("delivered: %+v %v", got, err)
	}
	ok, err := RequeueInbox(ctx, s, id, "delivered but never acknowledged")
	if err != nil || !ok {
		t.Fatal("requeue")
	}
	if inboxCol(t, s, id, "notify_turn_id") != "turn-7" || inboxCol(t, s, id, "notify_delivery") != "unknown" {
		t.Error("unknown delivery stays unknown and keeps its turn")
	}
	for i := 0; i < 5; i++ {
		if err := DeferNotify(ctx, s, []string{id}, "2000-01-01T00:00:00Z", "nope"); err != nil {
			t.Fatal(err)
		}
	}
	if inboxCol(t, s, id, "state") != "pending" {
		t.Error("still owed, never swallowed")
	}
	execStore(t, s, "UPDATE supervisor_inbox SET state='handled' WHERE id=?", id)
	before := inboxCol(t, s, id, "notify_attempts")
	if err := DeferNotify(ctx, s, []string{id}, "x", "x"); err != nil {
		t.Fatal(err)
	}
	if inboxCol(t, s, id, "notify_attempts") != before {
		t.Error("a handled event is not deferred")
	}
}

func TestGivingUpAndWakingTheOtherRoleLandTogether(t *testing.T) {
	s, ctx := shadowStore(t, "CREATE TABLE notice_fault (id INTEGER PRIMARY KEY); CREATE TRIGGER fail_notice BEFORE INSERT ON supervisor_inbox WHEN NEW.kind='inbox_gave_up' AND EXISTS (SELECT 1 FROM notice_fault) BEGIN SELECT RAISE(ABORT, 'boom'); END;"), context.Background()
	id, _, err := supervisorinbox.PushInbox(ctx, s, "k1", "bot_request", nil, nil, nil, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	moved, err := GiveUpInboxAndNotify(ctx, s, id, "why", "inbox_gave_up:"+id, nil, nil, map[string]any{"to_role": "responder"})
	if err != nil || moved {
		t.Fatalf("a pending event is not given up: %v %v", moved, err)
	}
	execStore(t, s, "UPDATE supervisor_inbox SET state='delivered' WHERE id=?", id)
	execStore(t, s, "INSERT INTO notice_fault (id) VALUES (1)")
	if _, err := GiveUpInboxAndNotify(ctx, s, id, "why", "inbox_gave_up:"+id, nil, nil, map[string]any{}); err == nil {
		t.Fatal("the notice write failed; the call must fail")
	}
	if inboxCol(t, s, id, "state") != "delivered" {
		t.Fatal("a failed notice rolls the give-up back")
	}
	execStore(t, s, "DELETE FROM notice_fault")
	moved, err = GiveUpInboxAndNotify(ctx, s, id, "why", "inbox_gave_up:"+id, nil, nil, map[string]any{})
	if err != nil || !moved {
		t.Fatal(err)
	}
	if inboxCol(t, s, id, "state") != "gave_up" || inboxState(t, s, "inbox_gave_up:"+id) != "pending" {
		t.Error("gave_up and the notice land together")
	}
	moved, err = GiveUpInboxAndNotify(ctx, s, id, "why", "inbox_gave_up:"+id, nil, nil, map[string]any{})
	if err != nil || moved {
		t.Error("only once")
	}
}
