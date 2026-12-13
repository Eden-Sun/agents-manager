package quota

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func persistedHoldIDs(ctx context.Context, q db.CoreConn) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id
		WHERE t.status = 'queued' AND t.quota_hold IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(db.StrictDests(&id)...); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func HeldCodexBots(ctx context.Context, d CoreReader, recentlyHeld func(botID string) bool) []db.Bot {
	var bots []db.Bot
	var heldIDs map[string]bool
	err := d.Read(func(q db.CoreConn) error {
		ids, err := persistedHoldIDs(ctx, q)
		if err != nil {
			slog.Warn("reset credit: cannot read the persisted quota holds", "error", err)
			ids = map[string]bool{}
		}
		heldIDs = ids
		list, err := db.CodexBots(ctx, q)
		if err != nil {
			return err
		}
		bots = list
		return nil
	})
	if err != nil {
		slog.Warn("reset credit: cannot read the codex bots", "error", err)
		return nil
	}
	out := make([]db.Bot, 0, len(bots))
	for _, b := range bots {
		if heldIDs[b.ID] || recentlyHeld(b.ID) {
			out = append(out, b)
		}
	}
	return out
}
