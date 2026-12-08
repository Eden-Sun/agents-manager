package turnctl

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

const apiTerminalSQL = "UPDATE turns\n" +
	"            SET status=?, completed_at=COALESCE(completed_at, ?)\n" +
	"          WHERE id=? AND run_id=? AND status='in_flight'\n" +
	"            AND EXISTS (\n" +
	"                SELECT 1\n" +
	"                  FROM runs r\n" +
	"                  JOIN bots b ON b.id=r.bot_id\n" +
	"                  JOIN conversations c ON c.id=turns.conversation_id\n" +
	"                 WHERE r.id=turns.run_id AND r.id=? AND r.state='running'\n" +
	"                   AND b.id=? AND b.kind IN " + kinds.APISQLList + " AND b.deleted_at IS NULL\n" +
	"                   AND c.bot_id=b.id\n" +
	"            )"

const apiAbandonSQL = "UPDATE turns SET status='failed', completed_at=COALESCE(completed_at,?), delivery=CASE WHEN status='queued' THEN 'failed' ELSE delivery END WHERE run_id=? AND status IN ('in_flight','queued') AND EXISTS (SELECT 1 FROM conversations c JOIN runs r ON r.bot_id=c.bot_id JOIN bots b ON b.id=r.bot_id WHERE c.id=turns.conversation_id AND b.id=? AND b.kind IN " +
	kinds.APISQLList + " AND r.id=? AND r.state IN ('starting','running','stopping'))"

func CompleteAPIBotOn(ctx context.Context, q db.CoreConn, botID, runID, turnID string) (Outcome, error) {
	return apiTerminalOn(ctx, q, botID, runID, turnID, "completed", "API-bot joined completion")
}

func FailAPIBotOn(ctx context.Context, q db.CoreConn, botID, runID, turnID string) (Outcome, error) {
	return apiTerminalOn(ctx, q, botID, runID, turnID, "failed", "API-bot joined failure")
}

func apiTerminalOn(ctx context.Context, q db.CoreConn, botID, runID, turnID, to, why string) (Outcome, error) {
	if err := edge("in_flight", to, why); err != nil {
		return Outcome{}, err
	}
	res, err := q.ExecContext(ctx, apiTerminalSQL, to, db.Now(), turnID, runID, runID, botID)
	if err != nil {
		return Outcome{}, err
	}
	n, err := res.RowsAffected()
	switch {
	case err != nil:
		return Outcome{}, err
	case n == 1:
		return Outcome{Kind: Applied}, nil
	case n == 0:
		return settledOrFenced(ctx, q, turnID, "in_flight", to, why, "exact API-bot owner is no longer live")
	}
	return Outcome{}, errors.New("API-bot completion changed more than one turn")
}

func AbandonAPIRunTurnsOn(ctx context.Context, q db.CoreConn, botID, runID string) (int64, error) {
	for _, from := range []string{"in_flight", "queued"} {
		if err := edge(from, "failed", "API-bot restart abandonment"); err != nil {
			return 0, err
		}
	}
	res, err := q.ExecContext(ctx, apiAbandonSQL, db.Now(), runID, botID, runID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
