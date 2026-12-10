package store

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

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

func TestHoldEndsTheConflictStreakAndSpendsNothing(t *testing.T) {
	s, ctx := shadow(t)
	rowWith(t, s, "q", "queued", 1)
	if err := DeferConflict(ctx, s, "q", "2099-01-01T00:00:00Z", "busy"); err != nil {
		t.Fatal(err)
	}
	if assignmentCol(t, s, "q", "conflict_since") == nil {
		t.Fatal("defer_conflict starts the streak")
	}
	if err := Hold(ctx, s, "q", "2099-01-03T00:00:00Z", "window"); err != nil {
		t.Fatal(err)
	}
	if assignmentCol(t, s, "q", "conflict_since") != nil || assignmentCol(t, s, "q", "attempts").(int64) != 0 || assignmentCol(t, s, "q", "next_attempt_at") != "2099-01-03T00:00:00Z" {
		t.Error("hold ends the streak and spends nothing")
	}
}

func TestQuotaBlockedAllListsOldestFirst(t *testing.T) {
	s, ctx := shadow(t)
	rowWith(t, s, "b", "quota_blocked", 1)
	rowWith(t, s, "a", "quota_blocked", 1)
	execStore(t, s, "UPDATE supervisor_assignments SET updated_at='2026-01-02' WHERE id='b'")
	execStore(t, s, "UPDATE supervisor_assignments SET updated_at='2026-01-01' WHERE id='a'")
	rows, err := QuotaBlockedAll(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if ids(rows) != "a,b," {
		t.Fatalf("got %s", ids(rows))
	}
}

func TestAHandledNotificationIsNotDeferred(t *testing.T) {
	s, ctx := shadow(t)
	if _, err := GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	id, _, err := supervisorinbox.PushInbox(ctx, s, "k1", "assignment_completed", nil, nil, nil, map[string]any{})
	if err != nil {
		t.Fatal(err)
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
