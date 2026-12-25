package runstate

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
)

var Live = []string{"starting", "running", "stopping"}

type Moved bool

const (
	Applied Moved = true
	Lost    Moved = false
)

func Transition(ctx context.Context, tx db.CoreConn, runID string, from []string, to string, agentStatus *string) (Moved, error) {
	if to == "stopped" || to == "exited" {
		if _, err := turnctl.WaitersFollowFirstSent(ctx, tx, runID); err != nil {
			return Lost, err
		}
	}
	moved, err := cas(ctx, tx, runID, from, to, agentStatus, "")
	if err != nil || moved != Applied || to != "running" {
		return moved, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM bot_sleeps WHERE bot_id = (SELECT bot_id FROM runs WHERE id = ? AND state = 'running')", runID); err != nil {
		return Lost, err
	}
	return moved, nil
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
