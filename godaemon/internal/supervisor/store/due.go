package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const ownerExpr = "COALESCE(claimed_by, role)"

type InboxRow struct {
	ID             string  `db:"id"`
	EventKey       string  `db:"event_key"`
	AssignmentID   *string `db:"assignment_id"`
	BotID          *string `db:"bot_id"`
	TurnID         *string `db:"turn_id"`
	Kind           string  `db:"kind"`
	PayloadJSON    string  `db:"payload_json"`
	State          string  `db:"state"`
	NotifyTurnID   *string `db:"notify_turn_id"`
	NotifyDelivery *string `db:"notify_delivery"`
	NotifyAttempts int64   `db:"notify_attempts"`
	NotifyNextAt   *string `db:"notify_next_at"`
	NotifyError    *string `db:"notify_error"`
	DeliveredAt    *string `db:"delivered_at"`
	CreatedAt      string  `db:"created_at"`
	UpdatedAt      string  `db:"updated_at"`
	Role           *string `db:"role"`
	Wake           *int64  `db:"wake"`
	ClaimedBy      *string `db:"claimed_by"`
	AckedBy        *string `db:"acked_by"`
	MergedInto     *string `db:"merged_into"`
}

func dueForSQL(role Role, responderConfigured bool) string {
	owned, cap := "", ""
	switch {
	case role == RolePatrol && responderConfigured:
		owned = ownerExpr + "='patrol'"
		cap = "notify_attempts < ?1"
	case role == RolePatrol:
		owned = ownerExpr + " IN ('patrol','responder')"
		cap = "(" + ownerExpr + "='responder' OR notify_attempts < ?1)"
	default:
		owned = ownerExpr + "='responder'"
		cap = "?1 = ?1"
	}
	return strings.NewReplacer(
		"{owned}", owned,
		"{next_at}", tsSQL("notify_next_at"),
		"{cap}", cap,
	).Replace(dueForTemplate)
}

func PatrolDueFor(ctx context.Context, s *db.CoreStore, role Role, responderConfigured bool, now string, maxAttempts int64) ([]InboxRow, error) {
	stmt := dueForSQL(role, responderConfigured)
	var out []InboxRow
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryAll[InboxRow](ctx, q, stmt, maxAttempts, SupervisorID, now)
		if err != nil {
			return fmt.Errorf("due_for: %w", err)
		}
		return nil
	})
	return out, err
}
