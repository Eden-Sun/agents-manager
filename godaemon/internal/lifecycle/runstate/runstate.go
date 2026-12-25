package runstate

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var Live = []string{"starting", "running", "stopping"}

type Moved bool

const (
	Applied Moved = true
	Lost    Moved = false
)

func Transition(ctx context.Context, tx db.CoreConn, runID string, from []string, to string, agentStatus *string) (Moved, error) {
	moved, err := cas(ctx, tx, runID, from, to, agentStatus, "")
	if err != nil || moved != Applied || to != "running" {
		return moved, err
	}
	if err := CameUp(ctx, tx, runID); err != nil {
		return Lost, err
	}
	return moved, nil
}

func Kept(ctx context.Context, tx db.CoreConn, runID, was string) error {
	if was == "starting" {
		return CameUp(ctx, tx, runID)
	}
	return clearSleep(ctx, tx, runID)
}

func clearSleep(ctx context.Context, tx db.CoreConn, runID string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM bot_sleeps WHERE bot_id = (SELECT bot_id FROM runs WHERE id = ? AND state = 'running')", runID)
	return err
}

func CameUp(ctx context.Context, tx db.CoreConn, runID string) error {
	if err := clearSleep(ctx, tx, runID); err != nil {
		return err
	}
	bot, err := firstUp(ctx, tx, runID)
	if err == nil && bot != "" {
		db.NoteRunUp(tx, bot)
	}
	return err
}

func firstUp(ctx context.Context, tx db.CoreConn, runID string) (bot string, err error) {
	rows, err := tx.QueryContext(ctx, "UPDATE runs SET up_at = ? WHERE id = ? AND state = 'running' AND up_at IS NULL RETURNING bot_id", db.Now(), runID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&bot); err != nil {
			return "", err
		}
	}
	return bot, rows.Err()
}

func Relabel(ctx context.Context, tx db.CoreConn, runID, from, to string) (Moved, error) {
	return cas(ctx, tx, runID, []string{from}, to, nil,
		` AND NOT EXISTS (SELECT 1 FROM runs o WHERE o.bot_id = runs.bot_id AND o.id <> runs.id AND o.state IN ('starting','running','stopping'))`)
}

func cas(ctx context.Context, q db.CoreConn, runID string, from []string, to string, agentStatus *string, guard string) (Moved, error) {
	terminal := to == "stopped" || to == "exited"
	stmt := "UPDATE runs SET state = ?, agent_status = COALESCE(?, agent_status), ended_at = CASE WHEN ? THEN COALESCE(ended_at, ?) ELSE ended_at END WHERE id = ? AND state IN (" +
		strings.TrimSuffix(strings.Repeat("?,", len(from)), ",") + ")" + guard
	args := []any{to, agentStatus, terminal, db.Now(), runID}
	for _, s := range from {
		args = append(args, s)
	}
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return Lost, err
	}
	n, err := res.RowsAffected()
	return Moved(n > 0), err
}
