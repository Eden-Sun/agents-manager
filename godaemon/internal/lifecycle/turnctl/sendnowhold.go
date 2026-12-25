package turnctl

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	heldSQL        = "status='in_flight' AND run_id IS NULL AND claimed_from_queue=1"
	replacementSQL = "SELECT EXISTS(SELECT 1 FROM turns t WHERE t.client_request_id=? AND t.conversation_id=(SELECT conversation_id FROM turns WHERE id=?))\n" +
		"              OR EXISTS(SELECT 1 FROM codex_steers s WHERE s.client_request_id=? AND s.message_id IS NOT NULL\n" +
		"                AND s.bot_id=(SELECT c.bot_id FROM conversations c JOIN turns t ON t.conversation_id=c.id WHERE t.id=?))"
)

const SendNowRequestPrefix = "queued-send-now:"

func SendNowRequestID(turnID string) string { return SendNowRequestPrefix + turnID }

func HoldForSendNow(ctx context.Context, q db.CoreConn, turnID string) (bool, error) {
	if err := edge("queued", "in_flight", "現在插入"); err != nil {
		return false, err
	}
	return cas(ctx, q, "UPDATE turns SET status='in_flight', run_id=NULL, claimed_from_queue=1 WHERE id=? AND status='queued'", turnID)
}

func ReleaseSendNowHold(ctx context.Context, q db.CoreConn, turnID string) error {
	if err := edge("in_flight", "queued", "現在插入沒有送出"); err != nil {
		return err
	}
	done, err := cas(ctx, q, "UPDATE turns SET status='queued' WHERE id=? AND "+heldSQL, turnID)
	if err == nil && !done {
		err = fmt.Errorf("turn %s is not held for a send-now", turnID)
	}
	return err
}

func HeldForSendNow(ctx context.Context, q db.CoreConn, turnID string) (bool, error) {
	ids, err := turnIDs(ctx, q, "SELECT id FROM turns WHERE id=? AND "+heldSQL, turnID)
	return len(ids) > 0, err
}

func SendNowReplacementRecorded(ctx context.Context, q db.CoreConn, turnID string) (bool, error) {
	crid := SendNowRequestID(turnID)
	rows, err := q.QueryContext(ctx, replacementSQL, crid, turnID, crid, turnID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var recorded bool
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&recorded)...); err != nil {
			return false, err
		}
	}
	return recorded, rows.Err()
}
