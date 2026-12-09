package quota

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func HeldCodexBots(ctx context.Context, d CoreReader, recentlyHeld func(botID string) bool) ([]db.Bot, error) {
	var heldIDs map[string]bool
	var bots []db.Bot
	err := d.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT DISTINCT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id
			WHERE t.status = 'queued' AND t.quota_hold IS NOT NULL`)
		if err != nil {
			return fmt.Errorf("讀取已保存的額度停工：%w", err)
		}
		defer rows.Close()
		heldIDs = map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			heldIDs[id] = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
		bots, err = db.CodexBots(ctx, q)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]db.Bot, 0, len(bots))
	for _, b := range bots {
		if heldIDs[b.ID] || recentlyHeld(b.ID) {
			out = append(out, b)
		}
	}
	return out, nil
}
