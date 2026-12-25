package turnctl

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const UserQueueLimit = 3

const (
	userQueueSQL = "SELECT id, awaits_start, COUNT(*) OVER () FROM turns WHERE conversation_id=? AND status='queued' AND queue_class='user' ORDER BY created_at, id LIMIT 1"
	runIsUpSQL   = "UPDATE turns SET awaits_idle=1, awaits_start=0, start_error=NULL WHERE status='queued' AND queue_class='user' AND awaits_start=1 AND conversation_id "
	firstSentSQL = "IN (SELECT first.conversation_id FROM turns first JOIN runs r ON r.id=first.run_id\n" +
		"           WHERE first.run_id=? AND first.queue_class='user' AND first.awaits_start=1 AND first.status<>'queued' AND first.delivery NOT IN ('pending','failed')\n" +
		"             AND turns.created_at<=COALESCE(r.ended_at, turns.created_at)\n" +
		"             AND NOT EXISTS (SELECT 1 FROM runs o WHERE o.bot_id=r.bot_id AND o.id<>r.id AND o.state IN ('starting','running','stopping')))"
)

type UserQueue struct {
	Oldest      string
	AwaitsStart bool
	Queued      int64
}

type UserQueueFull struct{ UserQueue }

func (e *UserQueueFull) Error() string {
	return fmt.Sprintf("the user queue is full: %d of %d", e.Queued, UserQueueLimit)
}

func (e *UserQueueFull) Body() map[string]any {
	holder := "user"
	if e.AwaitsStart {
		holder = "start"
	}
	return map[string]any{"turn_id": e.Oldest, "limit": int64(UserQueueLimit), "queued": e.Queued, "holder": map[string]any{"kind": holder}}
}

func ReadUserQueue(ctx context.Context, q db.CoreConn, conv string) (UserQueue, error) {
	rows, err := q.QueryContext(ctx, userQueueSQL, conv)
	if err != nil {
		return UserQueue{}, err
	}
	defer rows.Close()
	var out UserQueue
	if rows.Next() {
		var awaitsStart int64
		if err := rows.Scan(db.StrictDests(&out.Oldest, &awaitsStart, &out.Queued)...); err != nil {
			return UserQueue{}, err
		}
		out.AwaitsStart = awaitsStart == 1
	}
	return out, rows.Err()
}

func AdmitQueued(ctx context.Context, q db.CoreConn, conv string, class ports.QueueClass) error {
	if class != ports.QueueClassUser {
		return nil
	}
	now, err := ReadUserQueue(ctx, q, conv)
	if err != nil {
		return err
	}
	if now.Queued >= UserQueueLimit {
		return &UserQueueFull{now}
	}
	return nil
}

func WaitingUserTurnsNowWaitForIdle(ctx context.Context, q db.CoreConn, conv string) ([]string, error) {
	return turnIDs(ctx, q, runIsUpSQL+"=? RETURNING id", conv)
}

func WaitersFollowFirstSent(ctx context.Context, q db.CoreConn, runID string) ([]string, error) {
	return turnIDs(ctx, q, runIsUpSQL+firstSentSQL+" RETURNING id", runID)
}

func WaitersFollowTurn(ctx context.Context, q db.CoreConn, turnID string) ([]string, error) {
	runs, err := turnIDs(ctx, q, "SELECT run_id FROM turns WHERE id=? AND run_id IS NOT NULL AND awaits_start=1", turnID)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return WaitersFollowFirstSent(ctx, q, runs[0])
}

func turnIDs(ctx context.Context, q db.CoreConn, stmt string, arg string) ([]string, error) {
	rows, err := q.QueryContext(ctx, stmt, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(db.StrictDests(&id)...); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
