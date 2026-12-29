package relay

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	WithdrawnBySender = "withdrawn by sender"
	WithdrawnByUser   = "withdrawn by user"

	msgSenderWithdrawn = "寄件者撤回了這則排隊訊息：沒有送出，不會再送。"

	sqlWithdrawRow  = "SELECT from_bot_id,to_bot_id,to_turn_id,state,error FROM relay_requests WHERE id=?"
	sqlWithdrawTurn = "SELECT status FROM turns WHERE id=?"
	sqlWithdrawMark = "UPDATE relay_requests SET state='failed',error=?,notified_at=?,processed_at=? WHERE id=? AND state IN ('pending','delivered')"
)

var (
	ErrWithdrawNotFound  = errors.New("relay request not found")
	ErrWithdrawForbidden = errors.New("relay request belongs to another bot")
)

type WithdrawRefusal struct{ Reason string }

func (e WithdrawRefusal) Error() string { return "relay withdraw refused: " + e.Reason }

func (d *Deps) WithdrawRequest(ctx context.Context, id, callerBot string) (string, error) {
	if err := d.ready(); err != nil {
		return "", err
	}
	unlock, err := d.Locks.Lock(ctx, "relay-request:"+id)
	if err != nil {
		return "", err
	}
	defer unlock()
	byUser := callerBot == ""
	marker, why := WithdrawnByUser, msgUserWithdrawn
	if !byUser {
		marker, why = WithdrawnBySender, msgSenderWithdrawn
	}
	var revoked *queue.Revoked
	var turnID string
	var refuse error
	err = d.read(func(q db.CoreConn) error {
		var from, to, state string
		var toTurn, reqErr sql.NullString
		found, err := scanOne(ctx, q, sqlWithdrawRow, []any{id}, &from, &to, &toTurn, &state, &reqErr)
		if err != nil {
			return err
		}
		if !found {
			refuse = ErrWithdrawNotFound
			return nil
		}
		if !byUser && callerBot != from {
			refuse = ErrWithdrawForbidden
			return nil
		}
		switch {
		case state == "failed" && reqErr.Valid && (reqErr.String == WithdrawnBySender || reqErr.String == WithdrawnByUser):
			refuse = WithdrawRefusal{Reason: "already_withdrawn"}
		case state == "failed":
			refuse = WithdrawRefusal{Reason: "already_failed"}
		case state == "answered":
			refuse = WithdrawRefusal{Reason: "already_answered"}
		case state == "notified":
			refuse = WithdrawRefusal{Reason: "already_notified"}
		case state != "pending" && state != "delivered":
			refuse = WithdrawRefusal{Reason: "already_delivered"}
		}
		if refuse != nil {
			return nil
		}
		tid := ns(toTurn)
		if tid == nil {
			existing, err := optString(ctx, q, sqlExistingTurn, to, "relay-request:"+id)
			if err != nil {
				return err
			}
			tid = existing
		}
		if tid == nil {
			return nil
		}
		var status string
		turnFound, err := scanOne(ctx, q, sqlWithdrawTurn, []any{*tid}, &status)
		if err != nil {
			return err
		}
		if !turnFound {
			return nil
		}
		switch status {
		case "queued":
			turnID = *tid
		case "completed", "completed_fallback":
			refuse = WithdrawRefusal{Reason: "already_answered"}
		default:
			refuse = WithdrawRefusal{Reason: "already_delivered"}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if refuse != nil {
		return "", refuse
	}
	err = d.write(ctx, func(q db.CoreConn) error {
		if turnID != "" {
			revoked, err = queue.RevokeQueuedTurnTx(ctx, q, ports.TurnID(turnID), why)
			if err != nil {
				return err
			}
			if revoked == nil {
				return WithdrawRefusal{Reason: "already_delivered"}
			}
		}
		res, err := q.ExecContext(ctx, sqlWithdrawMark, marker, db.Now(), db.Now(), id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return WithdrawRefusal{Reason: "already_delivered"}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if revoked != nil {
		if d.Announce != nil {
			d.Announce.AnnounceRevoked(ctx, ports.TurnID(turnID), *revoked)
		} else {
			slog.Warn("relay request withdraw: revoked turn not announced (announcer not wired)", "turn", turnID)
		}
	}
	return marker, nil
}
