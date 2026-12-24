package runtime

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

type HistoricalApplied int

const (
	HistorySkip HistoricalApplied = iota + 1
	HistoryLive
	HistoryUnresolved
)

func validHistorySQL(states string, includeOwner bool) string {
	owner := "(j.turn_id!=s.owner_turn_id AND j.revision<s.revision)"
	if includeOwner {
		owner = "((j.run_id=s.owner_run_id AND j.turn_id=s.owner_turn_id AND j.generation=s.generation AND j.revision=s.revision) OR (j.turn_id!=s.owner_turn_id AND j.revision<s.revision))"
	}
	ownerSettled := "EXISTS(SELECT 1 FROM api_bot_join_receipts latest WHERE latest.session_id=s.id AND latest.bot_id=b.id AND latest.run_id=s.owner_run_id AND latest.turn_id=s.owner_turn_id AND latest.generation=s.generation AND latest.revision=s.revision AND latest.state='applied') OR (EXISTS(SELECT 1 FROM turns ot WHERE ot.id=s.owner_turn_id AND ot.status IN ('completed','completed_fallback','failed')) AND NOT EXISTS(SELECT 1 FROM api_bot_join_receipts p WHERE p.session_id=s.id AND p.turn_id=s.owner_turn_id AND p.state!='applied')) OR (j.turn_id!=s.owner_turn_id AND j.revision<s.revision AND EXISTS(SELECT 1 FROM runs lr JOIN turns ot ON ot.run_id=lr.id WHERE lr.id=s.owner_run_id AND lr.bot_id=b.id AND lr.state IN ('starting','running','stopping') AND ot.id=s.owner_turn_id AND ot.status='in_flight') AND NOT EXISTS(SELECT 1 FROM api_bot_join_receipts p WHERE p.session_id=s.id AND p.turn_id=s.owner_turn_id))"
	return fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id JOIN runs r ON r.id=? AND r.bot_id=b.id JOIN turns t ON t.id=? AND t.run_id=r.id JOIN conversations c ON c.id=t.conversation_id AND c.bot_id=b.id JOIN api_bot_join_receipts j ON j.session_id=s.id AND j.bot_id=b.id AND j.run_id=r.id AND j.turn_id=t.id WHERE (%s) AND s.id=? AND b.id=? AND b.kind IN %s AND r.state IN %s AND j.state='applied' AND j.generation=? AND j.revision=? AND j.generation<=s.generation AND %s AND t.delivery='ok' AND ((j.outcome='completed' AND t.status='completed' AND j.final_text IS NOT NULL AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=1 AND EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.conversation_id=c.id AND m.role='assistant' AND m.source='transcript' AND m.incomplete=0 AND m.rewound_at IS NULL AND m.content=j.final_text)) OR (j.outcome IN ('failed','cancelled') AND t.status='failed' AND j.final_text IS NULL AND (SELECT count(*) FROM messages m WHERE m.turn_id=t.id AND m.role='assistant')=0)))",
		ownerSettled, kinds.APISQLList, states, owner)
}

func scalarOn(ctx context.Context, q db.CoreConn, query string, args ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&n)...); err != nil {
			return false, err
		}
	}
	return n != 0, rows.Err()
}

func historyValid(ctx context.Context, q db.CoreConn, item core.Pending, states string, includeOwner bool) (bool, error) {
	id := item.Identity
	return scalarOn(ctx, q, validHistorySQL(states, includeOwner), id.RunID, id.TurnID, id.SessionID, id.BotID, id.Generation, item.Revision)
}

func (rc *Recovery) classify(ctx context.Context, item core.Pending) (HistoricalApplied, error) {
	result := HistoryUnresolved
	err := rc.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT r.state FROM runs r JOIN bots b ON b.id=r.bot_id WHERE b.id=? AND b.kind IN "+kinds.APISQLList+" AND r.id=?", item.Identity.BotID, item.Identity.RunID)
		if err != nil {
			return err
		}
		var state string
		found := rows.Next()
		if found {
			err = rows.Scan(db.StrictDests(&state)...)
		} else {
			err = rows.Err()
		}
		if cerr := rows.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		switch state {
		case "running", "starting", "stopping":
			exact, err := core.MatchesOn(ctx, q, item, core.ReceiptApplied)
			if err != nil {
				return err
			}
			valid := false
			if exact {
				if valid, err = historyValid(ctx, q, item, "('"+state+"')", state != "running"); err != nil {
					return err
				}
			}
			result = HistoryLive
			if exact && valid {
				result = HistorySkip
			}
		case "stopped", "exited":
			exact, err := core.MatchesOn(ctx, q, item, core.ReceiptApplied)
			if err != nil {
				return err
			}
			valid, err := historyValid(ctx, q, item, "('stopped','exited')", true)
			if err != nil {
				return err
			}
			if exact && valid {
				result = HistorySkip
			}
		}
		return nil
	})
	if err != nil {
		return 0, ErrRecoveryStorage
	}
	return result, nil
}
