package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	deferConflictSQL = `UPDATE supervisor_assignments SET busy_rounds=busy_rounds+1, next_attempt_at=?, error=?,
                conflict_since=COALESCE(conflict_since, ?), updated_at=?
          WHERE id=? AND status='queued'`

	openAssignmentCountTemplate = `SELECT COUNT(*) FROM supervisor_assignments WHERE supervisor_id=?
           AND status IN ({})`

	awaitingReviewCountSQL = `SELECT COUNT(*) FROM supervisor_assignments WHERE supervisor_id=? AND status='awaiting_review'`

	openInboxCountSQL = `SELECT COUNT(*) FROM supervisor_inbox WHERE supervisor_id=? AND state!='handled'`

	markDeliveredInboxSQL = `UPDATE supervisor_inbox
                SET state='delivered', notify_turn_id=?, notify_delivery=?, delivered_at=?,
                    notify_attempts=notify_attempts+1, notify_next_at=NULL, notify_error=NULL, updated_at=?
              WHERE id=? AND state!='handled'`

	deferNotifySQL = `UPDATE supervisor_inbox
                SET notify_attempts=notify_attempts+1, notify_next_at=?, notify_error=?, updated_at=?
              WHERE id=? AND state!='handled'`

	giveUpInboxSQL = `UPDATE supervisor_inbox SET state='gave_up', notify_error=?, notify_next_at=NULL, updated_at=?
          WHERE id=? AND state='delivered'`

	pendingInboxSQL = `SELECT * FROM supervisor_inbox WHERE supervisor_id=? AND state='pending' ORDER BY created_at ASC`

	deliveredInboxSQL = `SELECT * FROM supervisor_inbox WHERE supervisor_id=? AND state='delivered'
          ORDER BY COALESCE(delivered_at, updated_at) ASC`

	dueInboxTemplate = `SELECT * FROM supervisor_inbox WHERE supervisor_id=? AND state='pending'
           AND (notify_next_at IS NULL OR {next_at} <= ?)
           AND notify_attempts < ?
          ORDER BY created_at ASC, id ASC`

	exhaustedOwnedTemplate = `state='pending' AND notify_attempts >= ? AND COALESCE({owner}, 'patrol')='patrol'`

	exhaustedCountTemplate = `SELECT COUNT(*) FROM supervisor_inbox WHERE supervisor_id=? AND {owned}`

	exhaustedSampleTemplate = `SELECT * FROM supervisor_inbox WHERE supervisor_id=? AND {owned}
          ORDER BY created_at ASC, rowid ASC LIMIT ?`

	responderUndeliveredTemplate = `SELECT * FROM supervisor_inbox WHERE supervisor_id=? AND state='pending' AND notify_attempts >= ?
           AND {owner}='responder'
          ORDER BY created_at ASC, rowid ASC`
)

const ExhaustedScanLimit int64 = 20

type Exhausted struct {
	Events []InboxRow
	Total  int64
}

func DeferConflict(ctx context.Context, s *db.CoreStore, id, nextAttemptAt, why string) error {
	now := db.Now()
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, deferConflictSQL, nextAttemptAt, why, now, now, id)
		return err
	})
}

func OpenAssignmentCount(ctx context.Context, s *db.CoreStore) (int64, error) {
	stmt := strings.Replace(openAssignmentCountTemplate, "{}", supervisorinbox.SQLList(supervisorinbox.OpenStates), 1)
	return selectInt(ctx, s, stmt, SupervisorID)
}

func AwaitingReviewCount(ctx context.Context, s *db.CoreStore) (int64, error) {
	return selectInt(ctx, s, awaitingReviewCountSQL, SupervisorID)
}

func OpenInboxCount(ctx context.Context, s *db.CoreStore) (int64, error) {
	return selectInt(ctx, s, openInboxCountSQL, SupervisorID)
}

func PendingCount(ctx context.Context, s *db.CoreStore) (int64, error) {
	open, err := OpenAssignmentCount(ctx, s)
	if err != nil {
		return 0, err
	}
	inbox, err := OpenInboxCount(ctx, s)
	if err != nil {
		return 0, err
	}
	return open + inbox, nil
}

func MarkDeliveredInbox(ctx context.Context, s *db.CoreStore, ids []string, notifyTurnID, delivery string) error {
	now := db.Now()
	return s.Write(ctx, func(q db.CoreConn) error {
		for _, id := range ids {
			if _, err := execRows(ctx, q, markDeliveredInboxSQL, notifyTurnID, delivery, now, now, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func DeferNotify(ctx context.Context, s *db.CoreStore, ids []string, nextAt, why string) error {
	now := db.Now()
	return s.Write(ctx, func(q db.CoreConn) error {
		for _, id := range ids {
			if _, err := execRows(ctx, q, deferNotifySQL, nextAt, why, now, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func GiveUpInboxAndNotify(ctx context.Context, s *db.CoreStore, id, why, noticeKey string, assignmentID, botID *string, payload map[string]any) (bool, error) {
	var gaveUp bool
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		gaveUp, err = GiveUpInboxAndNotifyOn(ctx, q, id, why, noticeKey, assignmentID, botID, payload)
		return err
	})
	if err != nil {
		return false, err
	}
	return gaveUp, nil
}

func GiveUpInboxAndNotifyOn(ctx context.Context, q db.CoreConn, id, why, noticeKey string, assignmentID, botID *string, payload map[string]any) (bool, error) {
	n, err := execRows(ctx, q, giveUpInboxSQL, why, db.Now(), id)
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	if _, _, err := supervisorinbox.PushInboxTx(ctx, q, noticeKey, "inbox_gave_up", assignmentID, botID, nil, payload); err != nil {
		return false, err
	}
	return true, nil
}

func PendingInbox(ctx context.Context, s *db.CoreStore) ([]InboxRow, error) {
	return queryInbox(ctx, s, pendingInboxSQL, SupervisorID)
}

func DeliveredInbox(ctx context.Context, s *db.CoreStore) ([]InboxRow, error) {
	return queryInbox(ctx, s, deliveredInboxSQL, SupervisorID)
}

func DueInbox(ctx context.Context, s *db.CoreStore, now string, maxAttempts int64) ([]InboxRow, error) {
	stmt := strings.ReplaceAll(dueInboxTemplate, "{next_at}", tsSQL("notify_next_at"))
	return queryInbox(ctx, s, stmt, SupervisorID, now, maxAttempts)
}

func ExhaustedInbox(ctx context.Context, s *db.CoreStore, maxAttempts int64) (Exhausted, error) {
	owned := strings.ReplaceAll(exhaustedOwnedTemplate, "{owner}", ownerExpr)
	var out Exhausted
	err := s.Read(func(q db.CoreConn) error {
		total, err := selectIntTx(ctx, q, strings.ReplaceAll(exhaustedCountTemplate, "{owned}", owned), SupervisorID, maxAttempts)
		if err != nil {
			return err
		}
		events, err := queryAll[InboxRow](ctx, q, strings.ReplaceAll(exhaustedSampleTemplate, "{owned}", owned), SupervisorID, maxAttempts, ExhaustedScanLimit)
		if err != nil {
			return err
		}
		out = Exhausted{Events: events, Total: total}
		return nil
	})
	return out, err
}

func ResponderUndelivered(ctx context.Context, s *db.CoreStore, minAttempts int64) ([]InboxRow, error) {
	stmt := strings.ReplaceAll(responderUndeliveredTemplate, "{owner}", ownerExpr)
	return queryInbox(ctx, s, stmt, SupervisorID, minAttempts)
}

func DeliveryCriticalAnywhere(ctx context.Context, s *db.CoreStore) (bool, error) {
	_, err := selectInt(ctx, s, deliveryCriticalAnywhereSQL())
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func queryInbox(ctx context.Context, s *db.CoreStore, stmt string, args ...any) ([]InboxRow, error) {
	var out []InboxRow
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryAll[InboxRow](ctx, q, stmt, args...)
		return err
	})
	return out, err
}
