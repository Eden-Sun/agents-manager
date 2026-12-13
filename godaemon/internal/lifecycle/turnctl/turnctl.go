package turnctl

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Kind int

const (
	NotRun Kind = iota
	Applied
	Raced
	Missing
	Fenced
)

type Outcome struct {
	Kind   Kind
	Now    string
	Reason string
}

type DeliveryOnFail int

const (
	DeliveryKeep DeliveryOnFail = iota
	DeliveryFailed
	DeliveryFailedIfUnknown
)

func (d DeliveryOnFail) sql() string {
	switch d {
	case DeliveryKeep:
	case DeliveryFailed:
		return "'failed'"
	case DeliveryFailedIfUnknown:
		return "CASE WHEN delivery='unknown' THEN 'failed' ELSE delivery END"
	}
	return "delivery"
}

func edge(from, to, why string) error {
	if !db.IsLegalTurnTransition(from, to) {
		return fmt.Errorf("illegal turn status transition %s -> %s (%s)", from, to, why)
	}
	return nil
}

func cas(ctx context.Context, q db.CoreConn, query string, args ...any) (bool, error) {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func FailOn(ctx context.Context, q db.CoreConn, turnID string, delivery DeliveryOnFail, why string) (Outcome, error) {
	done, err := cas(ctx, q, "UPDATE turns SET status='failed', delivery="+delivery.sql()+", completed_at=COALESCE(completed_at, ?) WHERE id=? AND status='in_flight'", db.Now(), turnID)
	if err != nil {
		return Outcome{}, err
	}
	if done {
		return Outcome{Kind: Applied}, nil
	}
	return settled(ctx, q, turnID, "in_flight", "failed", why)
}

func SetStatusOn(ctx context.Context, q db.CoreConn, turnID, from, to, why string) (Outcome, error) {
	if err := edge(from, to, why); err != nil {
		return Outcome{}, err
	}
	done, err := cas(ctx, q, "UPDATE turns SET status=?, completed_at=CASE WHEN ? THEN COALESCE(completed_at, ?) ELSE completed_at END WHERE id=? AND status=?",
		to, db.IsTerminalTurnStatus(to), db.Now(), turnID, from)
	if err != nil {
		return Outcome{}, err
	}
	if done {
		return Outcome{Kind: Applied}, nil
	}
	return settled(ctx, q, turnID, from, to, why)
}

func ClaimQueued(ctx context.Context, q db.CoreConn, turnID, runID string) (Outcome, error) {
	if err := edge("queued", "in_flight", "認領排隊"); err != nil {
		return Outcome{}, err
	}
	withdrawn := "'" + strings.Join(WithdrawnAssignment[:], "','") + "'"
	done, err := cas(ctx, q, "UPDATE turns SET status='in_flight', run_id=?, auto_resend=0, claimed_from_queue=1\n"+
		"          WHERE id=? AND status='queued' AND EXISTS (SELECT 1 FROM runs WHERE id=? AND state='running')\n"+
		"            AND NOT EXISTS (SELECT 1 FROM supervisor_assignments a WHERE a.turn_id = turns.id AND a.status IN ("+withdrawn+"))\n"+
		"            AND "+ScheduledTurnAllowedSQL("turns.id")+" AND "+QueuedTurnGrantsOKSQL("turns.id"),
		runID, turnID, runID)
	if err != nil {
		return Outcome{}, err
	}
	if done {
		return Outcome{Kind: Applied}, nil
	}
	return settledOrFenced(ctx, q, turnID, "queued", "in_flight", "認領排隊", "要認領到的 run 已經不在跑、掛的交辦已經不要了，或專家派工的依據已失效")
}

func ReturnToQueue(ctx context.Context, q db.CoreConn, turnID, nextFlushAt string) (Outcome, error) {
	return backToQueue(ctx, q, turnID, nextFlushAt, "flush_retries=flush_retries+1, ", "放回佇列")
}

func ReturnToQueueUnspent(ctx context.Context, q db.CoreConn, turnID, nextFlushAt string) (Outcome, error) {
	return backToQueue(ctx, q, turnID, nextFlushAt, "", "放回佇列（不花重試）")
}

func backToQueue(ctx context.Context, q db.CoreConn, turnID, nextFlushAt, spend, why string) (Outcome, error) {
	if err := edge("in_flight", "queued", why); err != nil {
		return Outcome{}, err
	}
	done, err := cas(ctx, q, "UPDATE turns SET status='queued', run_id=NULL, "+spend+"next_flush_at=? WHERE id=? AND status='in_flight'", nextFlushAt, turnID)
	if err != nil {
		return Outcome{}, err
	}
	if done {
		return Outcome{Kind: Applied}, nil
	}
	return settled(ctx, q, turnID, "in_flight", "queued", why)
}

func RetractQueued(ctx context.Context, q db.CoreConn, turnID string) (Outcome, error) {
	if err := edge("queued", "failed", "撤銷排隊"); err != nil {
		return Outcome{}, err
	}
	done, err := cas(ctx, q, "UPDATE turns SET status='failed', delivery='failed', completed_at=COALESCE(completed_at, ?), next_flush_at=NULL WHERE id=? AND status='queued'", db.Now(), turnID)
	if err != nil {
		return Outcome{}, err
	}
	if done {
		return Outcome{Kind: Applied}, nil
	}
	return settled(ctx, q, turnID, "queued", "failed", "撤銷排隊")
}

func statusOf(ctx context.Context, q db.CoreConn, turnID string) (string, bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT status FROM turns WHERE id=?", turnID)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", false, rows.Err()
	}
	var status string
	if err := rows.Scan(db.StrictDests(&status)...); err != nil {
		return "", false, err
	}
	return status, true, nil
}

func settledOrFenced(ctx context.Context, q db.CoreConn, turnID, from, to, why, fenced string) (Outcome, error) {
	now, found, err := statusOf(ctx, q, turnID)
	if err != nil {
		return Outcome{}, err
	}
	if found && now == from {
		slog.Info("turn 轉移沒發生：前提不成立", "turn", turnID, "from", from, "to", to, "why", why, "fenced", fenced)
		return Outcome{Kind: Fenced, Reason: fenced}, nil
	}
	return settled(ctx, q, turnID, from, to, why)
}

func settled(ctx context.Context, q db.CoreConn, turnID, from, to, why string) (Outcome, error) {
	now, found, err := statusOf(ctx, q, turnID)
	if err != nil {
		return Outcome{}, err
	}
	if !found {
		slog.Warn("turn 轉移沒發生：這一筆不存在", "turn", turnID, "from", from, "to", to, "why", why)
		return Outcome{Kind: Missing}, nil
	}
	slog.Info("turn 轉移沒發生：它已經不是預期的起點了", "turn", turnID, "from", from, "to", to, "now", now, "why", why)
	return Outcome{Kind: Raced, Now: now}, nil
}
