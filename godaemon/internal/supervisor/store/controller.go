package store

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	holdAssignment = `UPDATE supervisor_assignments SET next_attempt_at=?, error=?, conflict_since=NULL, updated_at=? WHERE id=? AND status='queued'`

	deferAssignment = `UPDATE supervisor_assignments SET attempts=attempts+1, next_attempt_at=?, error=?, updated_at=?
          WHERE id=? AND status='queued'`

	deferConflict = `UPDATE supervisor_assignments SET busy_rounds=busy_rounds+1, next_attempt_at=?, error=?,
                conflict_since=COALESCE(conflict_since, ?), updated_at=?
          WHERE id=? AND status='queued'`

	extendQuotaBlocked = "UPDATE supervisor_assignments SET resume_at=?, quota_retries=quota_retries+1, updated_at=? WHERE id=? AND status='quota_blocked'"

	quotaBlockedAll = "SELECT * FROM supervisor_assignments WHERE supervisor_id=? AND status='quota_blocked' ORDER BY updated_at ASC"

	settledWithoutEvent = `SELECT a.* FROM supervisor_assignments a
          WHERE a.supervisor_id=? AND a.status='awaiting_review' AND a.legacy_closed=0
            AND NOT EXISTS (SELECT 1 FROM supervisor_inbox i WHERE i.assignment_id=a.id
                              AND i.kind IN ('assignment_completed','assignment_failed'))
          ORDER BY a.updated_at ASC LIMIT ?`

	deferNotify = `UPDATE supervisor_inbox
                SET notify_attempts=notify_attempts+1, notify_next_at=?, notify_error=?, updated_at=?
              WHERE id=? AND state!='handled'`

	giveUpInbox = `UPDATE supervisor_inbox SET state='gave_up', notify_error=?, notify_next_at=NULL, updated_at=?
          WHERE id=? AND state='delivered'`

	deliveredInbox = `SELECT * FROM supervisor_inbox WHERE supervisor_id=? AND state='delivered'
          ORDER BY COALESCE(delivered_at, updated_at) ASC`
)

func writeExec(ctx context.Context, s *db.CoreStore, stmt string, args ...any) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	})
}

func Hold(ctx context.Context, s *db.CoreStore, id, until, why string) error {
	return writeExec(ctx, s, holdAssignment, until, why, db.Now(), id)
}

func Defer(ctx context.Context, s *db.CoreStore, id, nextAttemptAt, why string) error {
	return writeExec(ctx, s, deferAssignment, nextAttemptAt, why, db.Now(), id)
}

func DeferConflict(ctx context.Context, s *db.CoreStore, id, nextAttemptAt, why string) error {
	now := db.Now()
	return writeExec(ctx, s, deferConflict, nextAttemptAt, why, now, now, id)
}

func ExtendQuotaBlocked(ctx context.Context, s *db.CoreStore, id, resumeAt string) error {
	return writeExec(ctx, s, extendQuotaBlocked, resumeAt, db.Now(), id)
}

func QuotaBlockedAll(ctx context.Context, s *db.CoreStore) ([]Assignment, error) {
	stmt := strings.Replace(quotaBlockedAll, "SELECT *", "SELECT "+supervisorinbox.AssignmentColumns, 1)
	return queryAssignments(ctx, s, stmt, SupervisorID)
}

func SettledWithoutEvent(ctx context.Context, s *db.CoreStore, limit int64) ([]Assignment, error) {
	stmt := strings.Replace(settledWithoutEvent, "SELECT a.*", "SELECT "+prefixed("a.", supervisorinbox.AssignmentColumns), 1)
	return queryAssignments(ctx, s, stmt, SupervisorID, limit)
}

func prefixed(prefix, cols string) string {
	parts := strings.Split(cols, ", ")
	for i, p := range parts {
		parts[i] = prefix + p
	}
	return strings.Join(parts, ", ")
}

func DeferNotify(ctx context.Context, s *db.CoreStore, ids []string, nextAt, why string) error {
	now := db.Now()
	return s.Write(ctx, func(q db.CoreConn) error {
		for _, id := range ids {
			if _, err := q.ExecContext(ctx, deferNotify, nextAt, why, now, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func GiveUpInboxAndNotify(ctx context.Context, s *db.CoreStore, id, why, noticeKey string, assignmentID, botID *string, payload map[string]any) (bool, error) {
	var moved bool
	err := s.Write(ctx, func(q db.CoreConn) error {
		n, err := execRows(ctx, q, giveUpInbox, why, db.Now(), id)
		if err != nil || n == 0 {
			return err
		}
		if _, _, err := supervisorinbox.PushInboxTx(ctx, q, noticeKey, "inbox_gave_up", assignmentID, botID, nil, payload); err != nil {
			return err
		}
		moved = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return moved, nil
}

func DeliveredInbox(ctx context.Context, s *db.CoreStore) ([]InboxRow, error) {
	var out []InboxRow
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryAll[InboxRow](ctx, q, deliveredInbox, SupervisorID)
		return err
	})
	return out, err
}
