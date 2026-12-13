package store

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	amendReviewEvidence = `UPDATE supervisor_reviews SET evidence=? WHERE id=? AND evidence IS ?`

	holdAssignment = `UPDATE supervisor_assignments SET next_attempt_at=?, error=?, conflict_since=NULL, updated_at=? WHERE id=? AND status='queued'`

	deferAssignment = `UPDATE supervisor_assignments SET attempts=attempts+1, next_attempt_at=?, error=?, updated_at=?
          WHERE id=? AND status='queued'`

	extendQuotaBlocked = `UPDATE supervisor_assignments SET resume_at=?, quota_retries=quota_retries+1, updated_at=? WHERE id=? AND status='quota_blocked'`

	selectQuotaBlockedAll = `SELECT * FROM supervisor_assignments WHERE supervisor_id=? AND status='quota_blocked' ORDER BY updated_at ASC`

	selectSettledWithoutEvent = `SELECT a.* FROM supervisor_assignments a
          WHERE a.supervisor_id=? AND a.status='awaiting_review' AND a.legacy_closed=0
            AND NOT EXISTS (SELECT 1 FROM supervisor_inbox i WHERE i.assignment_id=a.id
                              AND i.kind IN ('assignment_completed','assignment_failed'))
          ORDER BY a.updated_at ASC LIMIT ?`

	selectReviews = `SELECT id, decision, from_status, to_status, actor, source, reason, evidence, followup_assignment_id, created_at
           FROM supervisor_reviews WHERE assignment_id=? ORDER BY created_at ASC`
)

func LinkFollowup(ctx context.Context, s *db.CoreStore, id, followupID string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, linkFollowup, followupID, db.Now(), id)
		return err
	})
}

func AmendReviewEvidence(ctx context.Context, s *db.CoreStore, reviewID string, expected, evidence *string) (bool, error) {
	var moved bool
	err := s.Write(ctx, func(q db.CoreConn) error {
		n, err := execRows(ctx, q, amendReviewEvidence, evidence, reviewID, expected)
		moved = n > 0
		return err
	})
	return moved, err
}

func Hold(ctx context.Context, s *db.CoreStore, id, until, why string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, holdAssignment, until, why, db.Now(), id)
		return err
	})
}

func Defer(ctx context.Context, s *db.CoreStore, id, nextAttemptAt, why string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, deferAssignment, nextAttemptAt, why, db.Now(), id)
		return err
	})
}

func ExtendQuotaBlocked(ctx context.Context, s *db.CoreStore, id, resumeAt string) error {
	return s.Write(ctx, func(q db.CoreConn) error {
		_, err := execRows(ctx, q, extendQuotaBlocked, resumeAt, db.Now(), id)
		return err
	})
}

func QuotaBlockedAll(ctx context.Context, s *db.CoreStore) ([]Assignment, error) {
	stmt := strings.Replace(selectQuotaBlockedAll, "SELECT *", "SELECT "+supervisorinbox.AssignmentColumns, 1)
	return queryAssignments(ctx, s, stmt, supervisorinbox.SupervisorID)
}

func SettledWithoutEvent(ctx context.Context, s *db.CoreStore, limit int64) ([]Assignment, error) {
	stmt := strings.Replace(selectSettledWithoutEvent, "SELECT a.*", "SELECT "+supervisorinbox.AssignmentColumns, 1)
	return queryAssignments(ctx, s, stmt, supervisorinbox.SupervisorID, limit)
}

func Reviews(ctx context.Context, s *db.CoreStore, assignmentID string) ([]map[string]any, error) {
	var out []map[string]any
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, selectReviews, assignmentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, decision, from, to, actor, source, createdAt string
			var reason, evidence, followup *string
			if err := rows.Scan(db.StrictDests(&id, &decision, &from, &to, &actor, &source, &reason, &evidence, &followup, &createdAt)...); err != nil {
				return err
			}
			out = append(out, map[string]any{
				"id": id, "decision": decision, "from_status": from, "to_status": to,
				"actor": actor, "source": source, "reason": optValue(reason), "evidence": optValue(evidence),
				"followup_assignment_id": optValue(followup), "created_at": createdAt,
			})
		}
		return rows.Err()
	})
	return out, err
}

func optValue(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
