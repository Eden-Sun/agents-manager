package botops

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	forkOpSQL = `SELECT client_request_id, source_bot_id, requested_name, target_bot_id, session_id, name, state, run_id, start_error
           FROM fork_ops WHERE client_request_id = ?`
	insertForkOpSQL = `INSERT INTO fork_ops (client_request_id, source_bot_id, requested_name, target_bot_id, session_id, name, state, run_id, start_error, created_at, updated_at)
         VALUES (?,?,?,?,?,?,?,?,?,?,?)`
	setForkStateSQL = "UPDATE fork_ops SET state = ?, name = ?, run_id = ?, start_error = ?, updated_at = ? WHERE client_request_id = ?"
)

type forkOp struct {
	requestID     string
	sourceBotID   string
	requestedName string
	targetBotID   string
	sessionID     string
	name          string
	state         string
	runID         *string
	startError    *string
}

func loadForkOp(ctx context.Context, rt *Runtime, requestID string) (*forkOp, error) {
	return read(rt, func(q db.CoreConn) (*forkOp, error) {
		var op forkOp
		found, err := scanRow(ctx, q, forkOpSQL, []any{requestID}, &op.requestID, &op.sourceBotID, &op.requestedName, &op.targetBotID,
			&op.sessionID, &op.name, &op.state, &op.runID, &op.startError)
		if err != nil || !found {
			return nil, err
		}
		return &op, nil
	})
}

func (op *forkOp) insert(ctx context.Context, rt *Runtime) error {
	now := db.Now()
	return op.exec(ctx, rt, insertForkOpSQL, op.requestID, op.sourceBotID, op.requestedName, op.targetBotID, op.sessionID, op.name, op.state, op.runID, op.startError, now, now)
}

func (op *forkOp) settle(ctx context.Context, rt *Runtime, state string, runID, startError *string) error {
	if err := op.exec(ctx, rt, setForkStateSQL, state, op.name, runID, startError, db.Now(), op.requestID); err != nil {
		return err
	}
	op.state, op.runID, op.startError = state, runID, startError
	return nil
}

func (op *forkOp) exec(ctx context.Context, rt *Runtime, stmt string, args ...any) error {
	if err := rt.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	}); err != nil {
		return up(err)
	}
	return nil
}
