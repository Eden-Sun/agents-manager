package relay

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const deferRunningNoticeMaxSecs int64 = 600

const (
	sqlDeferRow         = "SELECT state,answered_at,to_turn_id FROM relay_requests WHERE id=?"
	sqlDeferTurnStatus  = "SELECT status FROM turns WHERE id=?"
	sqlDeferAdvanceTurn = "UPDATE relay_requests SET to_turn_id=? WHERE id=? AND state IN ('answered','delivered') AND to_turn_id=?"
)

func (d *Deps) backgroundStillRunning(ctx context.Context, bot string) (bool, error) {
	if d.Background == nil {
		return false, nil
	}
	run, err := d.activeRun(ctx, bot)
	if err != nil || run == nil {
		return false, err
	}
	var kind string
	if err := d.read(func(q db.CoreConn) error {
		return scanRequired(ctx, q, sqlBotKind, []any{bot}, &kind)
	}); err != nil {
		return false, err
	}
	return d.backgroundWorkRunning(ctx, run.ID, kind), nil
}

func (d *Deps) runningNoticeDeferral(ctx context.Context, id, from, to string, turn *string) (*string, bool, error) {
	if turn == nil {
		return turn, false, nil
	}
	var status string
	var answeredAt sql.NullString
	var dbState string
	var dbTurn sql.NullString
	if err := d.read(func(q db.CoreConn) error {
		var err error
		if err := scanRequired(ctx, q, sqlDeferTurnStatus, []any{*turn}, &status); err != nil {
			return err
		}
		found, err := scanOne(ctx, q, sqlDeferRow, []any{id}, &dbState, &answeredAt, &dbTurn)
		if err != nil || !found {
			return err
		}
		return nil
	}); err != nil {
		return turn, false, err
	}
	if dbState == "failed" || (status != "completed" && status != "completed_fallback") {
		return turn, false, nil
	}
	answeredStr := ""
	if answeredAt.Valid {
		answeredStr = answeredAt.String
	}
	age, ok := secsSince(answeredStr, time.Now())
	if ok && age >= deferRunningNoticeMaxSecs {
		return d.releaseWithNewestTurn(ctx, id, from, to, turn)
	}
	running, err := d.backgroundStillRunning(ctx, to)
	if err != nil {
		return turn, false, err
	}
	if running {
		return turn, true, nil
	}
	return d.releaseWithNewestTurn(ctx, id, from, to, turn)
}

func (d *Deps) releaseWithNewestTurn(ctx context.Context, id, from, to string, turn *string) (*string, bool, error) {
	scan, err := d.followScan(ctx, id, from, to, *turn)
	if err != nil {
		return turn, false, err
	}
	var cand *string
	for i := len(scan.Own) - 1; i >= 0 && cand == nil; i-- {
		t := scan.Own[i]
		if t.Status != "completed" && t.Status != "completed_fallback" {
			continue
		}
		var status string
		var reply sql.NullString
		if err := d.read(func(q db.CoreConn) error {
			return scanRequired(ctx, q, fill(sqlStatusReplyTmpl, db.TurnReplyContentSQL("t.id")), []any{t.ID}, &status, &reply)
		}); err != nil {
			return turn, false, err
		}
		if reply.Valid && strings.TrimSpace(reply.String) != "" && !(status == "completed_fallback" && ToolLogOnly(reply.String)) {
			idCopy := t.ID
			cand = &idCopy
		}
	}
	if cand == nil {
		return turn, false, nil
	}
	if err := d.exec(ctx, sqlDeferAdvanceTurn, *cand, id, *turn); err != nil {
		return turn, false, err
	}
	return cand, false, nil
}

func (d *Deps) WaitingBackground(ctx context.Context, id, to string) bool {
	var state string
	var answeredAt sql.NullString
	var dbTurn sql.NullString
	if err := d.read(func(q db.CoreConn) error {
		found, err := scanOne(ctx, q, sqlDeferRow, []any{id}, &state, &answeredAt, &dbTurn)
		if err != nil || !found {
			return err
		}
		return nil
	}); err != nil {
		return false
	}
	if state != "answered" {
		return false
	}
	answeredStr := ""
	if answeredAt.Valid {
		answeredStr = answeredAt.String
	}
	age, ok := secsSince(answeredStr, time.Now())
	if !ok || age >= deferRunningNoticeMaxSecs {
		return false
	}
	running, err := d.backgroundStillRunning(ctx, to)
	return err == nil && running
}
