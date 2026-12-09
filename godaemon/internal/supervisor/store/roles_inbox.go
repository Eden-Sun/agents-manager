package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	InboxSelectColumns = "id, event_key, assignment_id, bot_id, turn_id, kind, payload_json, state, notify_turn_id, notify_delivery, notify_attempts, notify_next_at, notify_error, delivered_at, created_at, updated_at, role, wake, claimed_by, acked_by, merged_into"

	MarkDeliveredSQL = `UPDATE supervisor_inbox
                SET state='delivered', claimed_by=?, notify_turn_id=?, notify_delivery=?, delivered_at=?,
                    notify_attempts=notify_attempts+1, notify_next_at=NULL, notify_error=NULL, updated_at=?
              WHERE id=? AND state!='handled' AND (claimed_by IS NULL OR claimed_by=?)`

	ackInboxTemplate = `UPDATE supervisor_inbox SET state='handled', acked_by=?, updated_at=?
          WHERE supervisor_id=? AND id=? AND state!='handled' AND {allowed}`

	selectAckOwner = "SELECT state, role, claimed_by FROM supervisor_inbox WHERE supervisor_id=? AND id=?"

	requeueInboxSQL = `UPDATE supervisor_inbox SET state='pending', notify_error=?, notify_next_at=NULL, updated_at=?
          WHERE id=? AND state='delivered'`

	dueForTemplate = `SELECT ` + InboxSelectColumns + ` FROM supervisor_inbox WHERE supervisor_id=? AND state='pending' AND {owned}
           AND (notify_next_at IS NULL OR {next_at} <= ?) AND {cap}
         ORDER BY created_at ASC, rowid ASC`

	listForTemplate = `SELECT ` + InboxSelectColumns + ` FROM supervisor_inbox WHERE supervisor_id=? {state} {owned} ORDER BY {order} LIMIT ?`

	compactHandledTemplate = `UPDATE supervisor_inbox
            SET payload_json = json_patch(
                    json_object('compacted', json('true'), 'original_bytes', length(payload_json)),
                    json_object('fingerprint', json_extract(payload_json, '$.fingerprint'),
                                'from_bot_id', json_extract(payload_json, '$.from_bot_id')))
          WHERE state = 'handled' AND length(payload_json) > ? AND {ts} <= ?`
)

const (
	CompactHandledAfterSecs = 24 * 3600
	CompactHandledMinBytes  = 16 * 1024
)

type InboxRow struct {
	ID             string
	EventKey       string
	AssignmentID   *string
	BotID          *string
	TurnID         *string
	Kind           string
	PayloadJSON    string
	State          string
	NotifyTurnID   *string
	NotifyDelivery *string
	NotifyAttempts int64
	NotifyNextAt   *string
	NotifyError    *string
	DeliveredAt    *string
	CreatedAt      string
	UpdatedAt      string
	Role           *string
	Wake           *int64
	ClaimedBy      *string
	AckedBy        *string
	MergedInto     *string
}

type AckOutcome struct {
	Kind  string
	Owner string
}

const (
	AckAcked          = "acked"
	AckAlreadyHandled = "already_handled"
	AckNotFound       = "not_found"
	AckClaimedByOther = "claimed_by_other"
)

func tsSQL(col string) string {
	return "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', " + col + "), " + col + ")"
}

func scanInbox(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]InboxRow, error) {
	var out []InboxRow
	for rows.Next() {
		var r InboxRow
		if err := rows.Scan(&r.ID, &r.EventKey, &r.AssignmentID, &r.BotID, &r.TurnID, &r.Kind, &r.PayloadJSON, &r.State,
			&r.NotifyTurnID, &r.NotifyDelivery, &r.NotifyAttempts, &r.NotifyNextAt, &r.NotifyError, &r.DeliveredAt,
			&r.CreatedAt, &r.UpdatedAt, &r.Role, &r.Wake, &r.ClaimedBy, &r.AckedBy, &r.MergedInto); err != nil {
			return nil, fmt.Errorf("scan supervisor_inbox：%w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func queryInbox(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]InboxRow, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("select supervisor_inbox：%w", err)
	}
	defer rows.Close()
	return scanInbox(rows)
}

func DueFor(ctx context.Context, s *db.CoreStore, role Role, responderConfigured bool, now string, maxAttempts int64) ([]InboxRow, error) {
	var owned, cap string
	switch {
	case role == RolePatrol && responderConfigured:
		owned, cap = OwnerExpr+"='patrol'", "notify_attempts < ?"
	case role == RolePatrol:
		owned = OwnerExpr + " IN ('patrol','responder')"
		cap = "(" + OwnerExpr + "='responder' OR notify_attempts < ?)"
	default:
		owned, cap = OwnerExpr+"='responder'", "1 = 1"
	}
	stmt := strings.NewReplacer("{owned}", owned, "{next_at}", tsSQL("notify_next_at"), "{cap}", cap).Replace(dueForTemplate)
	var out []InboxRow
	err := s.Read(func(q db.CoreConn) error {
		var err error
		args := []any{SupervisorID, now}
		if strings.Contains(cap, "?") {
			args = append(args, maxAttempts)
		}
		out, err = queryInbox(ctx, q, stmt, args...)
		return err
	})
	return out, err
}

func ListFor(ctx context.Context, s *db.CoreStore, role *Role, all bool, limit int64) ([]InboxRow, error) {
	owned := ""
	if role != nil {
		owned = "AND " + OwnerExpr + "='" + role.AsStr() + "'"
	}
	state, order := "AND state!='handled'", "created_at ASC, rowid ASC"
	if all {
		state, order = "", "created_at DESC, rowid DESC"
	}
	stmt := strings.NewReplacer("{state}", state, "{owned}", owned, "{order}", order).Replace(listForTemplate)
	var out []InboxRow
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryInbox(ctx, q, stmt, SupervisorID, limit)
		return err
	})
	return out, err
}

func MarkRoleDelivered(ctx context.Context, s *db.CoreStore, ids []string, role Role, turnID, delivery string) (int64, error) {
	now := db.Now()
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		for _, id := range ids {
			k, err := execRows(ctx, q, MarkDeliveredSQL, role.AsStr(), turnID, delivery, now, now, id, role.AsStr())
			if err != nil {
				return fmt.Errorf("mark supervisor_inbox delivered：%w", err)
			}
			n += k
		}
		return nil
	})
	return n, err
}

func AckRole(ctx context.Context, s *db.CoreStore, id string, actor Role, responderConfigured bool) (AckOutcome, error) {
	now := db.Now()
	allowed := OwnerExpr + "='" + actor.AsStr() + "'"
	if actor == RolePatrol && !responderConfigured {
		allowed = OwnerExpr + " IN ('patrol','responder')"
	}
	stmt := strings.ReplaceAll(ackInboxTemplate, "{allowed}", allowed)
	var out AckOutcome
	err := s.Write(ctx, func(q db.CoreConn) error {
		n, err := execRows(ctx, q, stmt, actor.AsStr(), now, SupervisorID, id)
		if err != nil {
			return fmt.Errorf("ack supervisor_inbox：%w", err)
		}
		if n > 0 {
			out = AckOutcome{Kind: AckAcked}
			return nil
		}
		rows, err := q.QueryContext(ctx, selectAckOwner, SupervisorID, id)
		if err != nil {
			return fmt.Errorf("select ack owner：%w", err)
		}
		defer rows.Close()
		if !rows.Next() {
			out = AckOutcome{Kind: AckNotFound}
			return rows.Err()
		}
		var state string
		var role, claimed *string
		if err := rows.Scan(&state, &role, &claimed); err != nil {
			return fmt.Errorf("scan ack owner：%w", err)
		}
		if state == "handled" {
			out = AckOutcome{Kind: AckAlreadyHandled}
			return nil
		}
		out = AckOutcome{Kind: AckClaimedByOther, Owner: ownerOrDefault(claimed, role)}
		return nil
	})
	return out, err
}

func ownerOrDefault(claimed, role *string) string {
	if claimed != nil {
		return *claimed
	}
	if role != nil {
		return *role
	}
	return "patrol"
}

func RequeueInbox(ctx context.Context, s *db.CoreStore, id, why string) (bool, error) {
	now := db.Now()
	var ok bool
	err := s.Write(ctx, func(q db.CoreConn) error {
		n, err := execRows(ctx, q, requeueInboxSQL, why, now, id)
		ok = n > 0
		return err
	})
	return ok, err
}

func CompactHandledPayloads(ctx context.Context, s *db.CoreStore, olderThanSecs, minBytes int64) (int64, error) {
	cutoff := db.IsoIn(-olderThanSecs)
	stmt := strings.ReplaceAll(compactHandledTemplate, "{ts}", tsSQL("updated_at"))
	var n int64
	err := s.Write(ctx, func(q db.CoreConn) error {
		var err error
		n, err = execRows(ctx, q, stmt, minBytes, cutoff)
		return err
	})
	return n, err
}
