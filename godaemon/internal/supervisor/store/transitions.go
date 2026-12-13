package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/assignmentstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	markDelivered = `UPDATE supervisor_assignments SET turn_id=?, delivery=?, status=?, attempts=attempts+1,
           next_attempt_at=NULL, conflict_since=NULL, updated_at=? WHERE id=? AND status IN ({from})`

	markUndeliverableFields = `UPDATE supervisor_assignments SET error=?, next_attempt_at=NULL, updated_at=? WHERE id=?`

	blockStaleQueueFields = `UPDATE supervisor_assignments SET error=?, updated_at=? WHERE id=?`

	selectTargetBot = `SELECT target_bot_id FROM supervisor_assignments WHERE id=?`

	selectTargetAndTurn = `SELECT target_bot_id, turn_id FROM supervisor_assignments WHERE id=?`

	selectSettleRow = `SELECT target_bot_id, turn_id, expects_review, status FROM supervisor_assignments WHERE id=?`

	settleAndNotify = `UPDATE supervisor_assignments
            SET status={land_on}, turn_status=?, evidence_complete=?,
                result=COALESCE(?, result), error=COALESCE(?, error), completed_at=?, updated_at=?
          WHERE id=? AND status IN ({from})`

	landOnCompletedUnlessReview = `CASE WHEN expects_review=0 THEN 'completed' ELSE 'awaiting_review' END`

	landOnAwaitingReview = `'awaiting_review'`

	parkQuotaBlocked = `UPDATE supervisor_assignments
            SET status='quota_blocked', resume_at=?, error=?, conflict_since=NULL, updated_at=?
          WHERE id=? AND status IN ({from})`

	resumeQuotaBlockedFields = `UPDATE supervisor_assignments
                SET quota_retries=quota_retries+1, resume_at=NULL, turn_id=NULL, delivery=NULL,
                    next_attempt_at=NULL, attempts=0, updated_at=?
              WHERE id=?`

	reviewWithFollowupStatus = `UPDATE supervisor_assignments
            SET status=?, review_decision=?, reviewed_by=?, reviewed_at=?, review_reason=?, updated_at=?
          WHERE id=? AND status=?`

	reviewFields = `UPDATE supervisor_assignments
            SET review_decision=?, reviewed_by=?, reviewed_at=?, review_reason=?,
                followup_assignment_id=COALESCE(?, followup_assignment_id), updated_at=?
          WHERE id=?`

	insertReview = `INSERT INTO supervisor_reviews
           (id, supervisor_id, assignment_id, decision, from_status, to_status, actor, source,
            reason, evidence, followup_assignment_id, created_at)
         VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`

	selectFollowupByCRID = `SELECT id, follow_up_of, target_bot_id, text FROM supervisor_assignments WHERE supervisor_id=? AND client_request_id=?`

	insertFollowup = `INSERT INTO supervisor_assignments
                       (id, supervisor_id, request_id, target_bot_id, client_request_id, text, status, attempts,
                        ownership_json, follow_up_of, expects_review, created_at, updated_at)
                     VALUES (?,?,?,?,?,?, 'queued', 0, ?, ?,
                             COALESCE((SELECT expects_review FROM supervisor_assignments WHERE id = ?), 1), ?, ?)`

	copyReviewRole = `UPDATE supervisor_assignments
                        SET review_role = (SELECT review_role FROM supervisor_assignments WHERE id = ?)
                      WHERE id = ?`

	linkFollowup = `UPDATE supervisor_assignments SET followup_assignment_id=?, updated_at=? WHERE id=?`
)

type Settled struct {
	Moved    bool
	EventNew bool
}

type FollowupSpec struct {
	TargetBotID     string
	ClientRequestID string
	Text            string
	Ownership       []string
	RequestID       *string
}

type Decided struct {
	Updated  supervisorinbox.Assignment
	Followup *supervisorinbox.Assignment
	ReviewID string
}

type FollowupIDTaken struct {
	ClientRequestID string
	AssignmentID    string
}

func (e *FollowupIDTaken) Error() string {
	return fmt.Sprintf("client_request_id %s already belongs to another assignment (%s)", e.ClientRequestID, e.AssignmentID)
}

func DecisionStatus(decision string) (string, bool) {
	switch decision {
	case "accept":
		return "completed", true
	case "fail":
		return "failed", true
	case "cancel":
		return "cancelled", true
	case "block":
		return "blocked", true
	case "followup":
		return "superseded", true
	}
	return "", false
}

func execRows(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func targetBot(ctx context.Context, q db.CoreConn, id string) (string, error) {
	rows, err := q.QueryContext(ctx, selectTargetBot, id)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", fmt.Errorf("supervisor_assignments %s：%w", id, sql.ErrNoRows)
	}
	var bot string
	if err := rows.Scan(db.StrictDests(&bot)...); err != nil {
		return "", err
	}
	return bot, rows.Err()
}

func MarkDelivered(ctx context.Context, s *db.CoreStore, id, turnID, delivery string) (bool, error) {
	status := "delivered"
	if delivery == "unknown" {
		status = "unknown"
	}
	stmt := strings.Replace(markDelivered, "{from}", supervisorinbox.SQLList(assignmentstate.SourcesFor(status)), 1)
	var moved bool
	err := s.Write(ctx, func(q db.CoreConn) error {
		n, err := execRows(ctx, q, stmt, turnID, delivery, status, db.Now(), id)
		moved = n > 0
		return err
	})
	return moved, err
}

func MarkUndeliverable(ctx context.Context, s *db.CoreStore, id, why, eventKey string, payload map[string]any) (bool, error) {
	var moved bool
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		moved, err = MarkUndeliverableOn(ctx, q, id, why, eventKey, payload)
		return err
	})
	if err != nil {
		return false, err
	}
	return moved, nil
}

func MarkUndeliverableOn(ctx context.Context, q db.CoreConn, id, why, eventKey string, payload map[string]any) (bool, error) {
	r, err := assignmentstate.SetStatusOn(ctx, q, id, assignmentstate.Queued, assignmentstate.Blocked, why)
	if err != nil || r.Outcome != assignmentstate.Applied {
		return false, err
	}
	if _, err := q.ExecContext(ctx, markUndeliverableFields, why, db.Now(), id); err != nil {
		return false, err
	}
	bot, err := targetBot(ctx, q, id)
	if err != nil {
		return false, err
	}
	if _, _, err := supervisorinbox.PushInboxTx(ctx, q, eventKey, "assignment_undeliverable", &id, &bot, nil, payload); err != nil {
		return false, err
	}
	return true, nil
}

func BlockStaleQueue(ctx context.Context, q db.CoreConn, id, why string) (bool, error) {
	r, err := assignmentstate.SetStatusOn(ctx, q, id, assignmentstate.Delivered, assignmentstate.Blocked, why)
	if err != nil {
		return false, err
	}
	if r.Outcome != assignmentstate.Applied {
		return false, nil
	}
	if _, err := q.ExecContext(ctx, blockStaleQueueFields, why, db.Now(), id); err != nil {
		return false, err
	}
	return true, nil
}

func SettleAndNotify(ctx context.Context, s *db.CoreStore, id, turnStatus string, evidenceComplete bool, result, errMsg *string, eventKey, kind string, payload map[string]any) (Settled, error) {
	var out Settled
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		out, err = SettleAndNotifyOn(ctx, q, id, turnStatus, evidenceComplete, result, errMsg, eventKey, kind, payload)
		return err
	})
	return out, err
}

func SettleAndNotifyOn(ctx context.Context, q db.CoreConn, id, turnStatus string, evidenceComplete bool, result, errMsg *string, eventKey, kind string, payload map[string]any) (Settled, error) {
	now := db.Now()
	landOn := landOnAwaitingReview
	if turnStatus == "completed" || turnStatus == "completed_fallback" {
		landOn = landOnCompletedUnlessReview
	}
	from := supervisorinbox.SQLList(assignmentstate.SourcesFor("awaiting_review"))
	stmt := strings.NewReplacer("{land_on}", landOn, "{from}", from).Replace(settleAndNotify)
	n, err := execRows(ctx, q, stmt, turnStatus, boolInt(evidenceComplete), result, errMsg, now, now, id)
	if err != nil || n == 0 {
		return Settled{}, err
	}
	rows, err := q.QueryContext(ctx, selectSettleRow, id)
	if err != nil {
		return Settled{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return Settled{}, rows.Err()
	}
	var bot string
	var turn *string
	var expectsReview int64
	var status string
	if err := rows.Scan(db.StrictDests(&bot, &turn, &expectsReview, &status)...); err != nil {
		return Settled{}, err
	}
	if expectsReview == 0 && status == "completed" {
		kind = "assignment_noticed"
		payload = withNotice(payload)
	}
	_, inserted, err := supervisorinbox.PushInboxTx(ctx, q, eventKey, kind, &id, &bot, turn, payload)
	if err != nil {
		return Settled{}, err
	}
	return Settled{Moved: true, EventNew: inserted}, nil
}

func withNotice(payload map[string]any) map[string]any {
	out := make(map[string]any, len(payload)+2)
	for k, v := range payload {
		out[k] = v
	}
	out["needs_review"] = false
	out["kind"] = "notice"
	return out
}

func ParkQuotaBlocked(ctx context.Context, s *db.CoreStore, id, resumeAt, why, eventKey string, payload map[string]any) (Settled, error) {
	var out Settled
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		out, err = ParkQuotaBlockedOn(ctx, q, id, resumeAt, why, eventKey, payload)
		return err
	})
	if err != nil {
		return Settled{}, err
	}
	return out, nil
}

func ParkQuotaBlockedOn(ctx context.Context, q db.CoreConn, id, resumeAt, why, eventKey string, payload map[string]any) (Settled, error) {
	stmt := strings.Replace(parkQuotaBlocked, "{from}", supervisorinbox.SQLList(assignmentstate.SourcesFor("quota_blocked")), 1)
	n, err := execRows(ctx, q, stmt, resumeAt, why, db.Now(), id)
	if err != nil || n == 0 {
		return Settled{}, err
	}
	rows, err := q.QueryContext(ctx, selectTargetAndTurn, id)
	if err != nil {
		return Settled{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return Settled{}, rows.Err()
	}
	var bot string
	var turn *string
	if err := rows.Scan(db.StrictDests(&bot, &turn)...); err != nil {
		return Settled{}, err
	}
	_, inserted, err := supervisorinbox.PushInboxTx(ctx, q, eventKey, "assignment_quota_blocked", &id, &bot, turn, payload)
	if err != nil {
		return Settled{}, err
	}
	return Settled{Moved: true, EventNew: inserted}, nil
}

func ResumeQuotaBlocked(ctx context.Context, s *db.CoreStore, id, eventKey string, payload map[string]any) (Settled, error) {
	var out Settled
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		out, err = ResumeQuotaBlockedOn(ctx, q, id, eventKey, payload)
		return err
	})
	if err != nil {
		return Settled{}, err
	}
	return out, nil
}

func ResumeQuotaBlockedOn(ctx context.Context, q db.CoreConn, id, eventKey string, payload map[string]any) (Settled, error) {
	r, err := assignmentstate.SetStatusOn(ctx, q, id, assignmentstate.QuotaBlocked, assignmentstate.Queued, "額度回來，重新排隊")
	if err != nil || r.Outcome != assignmentstate.Applied {
		return Settled{}, err
	}
	if _, err := q.ExecContext(ctx, resumeQuotaBlockedFields, db.Now(), id); err != nil {
		return Settled{}, err
	}
	bot, err := targetBot(ctx, q, id)
	if err != nil {
		return Settled{}, err
	}
	_, inserted, err := supervisorinbox.PushInboxTx(ctx, q, eventKey, "assignment_quota_resumed", &id, &bot, nil, payload)
	if err != nil {
		return Settled{}, err
	}
	return Settled{Moved: true, EventNew: inserted}, nil
}

func Review(ctx context.Context, s *db.CoreStore, id, decision, actor, source string, reason, evidence, followupID *string) (*supervisorinbox.Assignment, error) {
	to, ok := DecisionStatus(decision)
	if !ok {
		return nil, nil
	}
	var out *supervisorinbox.Assignment
	err := s.Write(ctx, func(q db.CoreConn) error {
		before, err := supervisorinbox.AssignmentByID(ctx, q, id)
		if err != nil || before == nil {
			return err
		}
		from, okFrom := assignmentstate.Parse(before.Status)
		toState, okTo := assignmentstate.Parse(to)
		if !okFrom || !okTo || !assignmentstate.Allowed(before.Status, to) {
			return nil
		}
		r, err := assignmentstate.SetStatusOn(ctx, q, id, from, toState, "review")
		if err != nil || r.Outcome != assignmentstate.Applied {
			return err
		}
		now := db.Now()
		if _, err := q.ExecContext(ctx, reviewFields, decision, actor, now, reason, followupID, now, id); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, insertReview, db.NewULID(), supervisorinbox.SupervisorID, id, decision, before.Status, to, actor, source, reason, evidence, followupID, now); err != nil {
			return err
		}
		out, err = supervisorinbox.AssignmentByID(ctx, q, id)
		return err
	})
	return out, err
}

func ReviewWithFollowup(ctx context.Context, s *db.CoreStore, id, expectStatus, decision, actor, source string, reason, evidence *string, followup *FollowupSpec) (*Decided, error) {
	to, ok := DecisionStatus(decision)
	if !ok {
		return nil, nil
	}
	var out *Decided
	err := s.Write(ctx, func(q db.CoreConn) error {
		now := db.Now()
		moved, err := execRows(ctx, q, reviewWithFollowupStatus, to, decision, actor, now, reason, now, id, expectStatus)
		if err != nil || moved == 0 {
			return err
		}
		var created *string
		if followup != nil {
			fid, err := followupAssignment(ctx, q, id, followup, now)
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, linkFollowup, fid, now, id); err != nil {
				return err
			}
			created = &fid
		}
		reviewID := db.NewULID()
		if _, err := q.ExecContext(ctx, insertReview, reviewID, supervisorinbox.SupervisorID, id, decision, expectStatus, to, actor, source, reason, evidence, created, now); err != nil {
			return err
		}
		updated, err := supervisorinbox.AssignmentByID(ctx, q, id)
		if err != nil {
			return err
		}
		if updated == nil {
			return fmt.Errorf("assignment %s 剛更新過卻讀不到", id)
		}
		var fu *supervisorinbox.Assignment
		if created != nil {
			if fu, err = supervisorinbox.AssignmentByID(ctx, q, *created); err != nil {
				return err
			}
		}
		out = &Decided{Updated: *updated, Followup: fu, ReviewID: reviewID}
		return nil
	})
	return out, err
}

func followupAssignment(ctx context.Context, q db.CoreConn, parentID string, f *FollowupSpec, now string) (string, error) {
	rows, err := q.QueryContext(ctx, selectFollowupByCRID, supervisorinbox.SupervisorID, f.ClientRequestID)
	if err != nil {
		return "", err
	}
	var existingID, target, text string
	var parent *string
	found := rows.Next()
	if found {
		if err := rows.Scan(db.StrictDests(&existingID, &parent, &target, &text)...); err != nil {
			rows.Close()
			return "", err
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()
	if found {
		if parent == nil || *parent != parentID || target != f.TargetBotID || text != f.Text {
			return "", &FollowupIDTaken{ClientRequestID: f.ClientRequestID, AssignmentID: existingID}
		}
		return existingID, nil
	}
	var ownership *string
	if len(f.Ownership) > 0 {
		j, err := serdejson.MarshalString(f.Ownership)
		if err != nil {
			return "", err
		}
		ownership = &j
	}
	newID := db.NewULID()
	if _, err := q.ExecContext(ctx, insertFollowup, newID, supervisorinbox.SupervisorID, f.RequestID, f.TargetBotID, f.ClientRequestID, f.Text, ownership, parentID, parentID, now, now); err != nil {
		return "", err
	}
	if _, err := q.ExecContext(ctx, copyReviewRole, parentID, newID); err != nil {
		return "", err
	}
	return newID, nil
}
