package stop

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
)

const idleNoticeClause = `AND EXISTS (SELECT 1 FROM child_done_state d WHERE d.child_id=runs.bot_id AND d.active=0 AND d.idle_at=? AND d.notified_at IS NOT NULL AND d.pending_turn_id IS NULL AND d.notified_background=0 AND (runs.agent_status_since IS NULL OR julianday(runs.agent_status_since)<=julianday(d.idle_at)) AND NOT EXISTS(SELECT 1 FROM child_done_sources s WHERE s.child_id=d.child_id AND s.covered=0) AND NOT EXISTS(SELECT 1 FROM relay_requests r JOIN bots b ON b.id=r.to_bot_id WHERE b.id=d.child_id AND b.parent_bot_id=r.from_bot_id AND (r.state IN ('pending','delivered','answered') OR (r.state='failed' AND r.notified_at IS NULL AND (r.alerted_at IS NULL OR r.error LIKE 'notification delivery unconfirmed%' OR EXISTS(SELECT 1 FROM turns rt JOIN conversations rc ON rc.id=rt.conversation_id AND rc.bot_id=b.id WHERE (rt.id=r.to_turn_id OR rt.client_request_id='relay-request:'||r.id) AND NOT EXISTS(SELECT 1 FROM child_done_sources cs WHERE cs.child_id=b.id AND cs.turn_id=rt.id AND cs.covered=1)))))) AND NOT EXISTS(SELECT 1 FROM relay_requests r JOIN bots b ON b.id=r.to_bot_id JOIN turns rt ON (rt.id=r.to_turn_id OR rt.client_request_id='relay-request:'||r.id) JOIN conversations rc ON rc.id=rt.conversation_id AND rc.bot_id=b.id WHERE b.id=d.child_id AND b.parent_bot_id=r.from_bot_id AND r.notified_at IS NOT NULL AND NOT EXISTS(SELECT 1 FROM child_done_sources cs WHERE cs.child_id=b.id AND cs.turn_id=rt.id AND cs.covered=1)) AND NOT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=d.child_id AND t.status IN ('completed','completed_fallback','failed') AND t.rowid>d.covered_rowid))`

func AdmitIdleStop(ctx context.Context, q db.CoreConn, runID, botID string, allowQueued bool, idleAt *string) (runstate.Moved, error) {
	stmt := `UPDATE runs SET state = 'stopping'
 WHERE id = ? AND state = 'running' AND agent_status = 'idle'
   AND NOT EXISTS (SELECT 1 FROM turns t WHERE t.run_id = runs.id AND t.status = 'in_flight')`
	args := []any{runID}
	if !allowQueued {
		stmt += ` AND NOT EXISTS (SELECT 1 FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE c.bot_id = ? AND t.status = 'queued')`
		args = append(args, botID)
	}
	if idleAt != nil {
		stmt += " " + idleNoticeClause
		args = append(args, *idleAt)
	}
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return runstate.Lost, err
	}
	n, err := res.RowsAffected()
	return runstate.Moved(n > 0), err
}
