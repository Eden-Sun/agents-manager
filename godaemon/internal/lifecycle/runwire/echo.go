package runwire

import (
	"context"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/delivertext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	sqlTurnPromptText   = "SELECT prompt_text FROM turns WHERE id = ?"
	sqlTurnUserMessages = "SELECT " + db.UserTextSQL("") + ", attachments_json, reply_quote_json FROM messages WHERE turn_id = ? AND " + db.UserSideSQL("") + " ORDER BY created_at"
)

func (b *Base) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	var out []string
	err := b.Store.Read(func(q db.CoreConn) error {
		var delivered *string
		rows, err := q.QueryContext(ctx, sqlTurnPromptText, turn)
		if err != nil {
			return err
		}
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&delivered)...); err != nil {
				rows.Close()
				return err
			}
		} else if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if delivered != nil && strings.TrimSpace(*delivered) != "" {
			out = append(out, *delivered)
		}
		msgs, err := q.QueryContext(ctx, sqlTurnUserMessages, turn)
		if err != nil {
			return err
		}
		defer msgs.Close()
		for msgs.Next() {
			var content string
			var attachments, reply *string
			if err := msgs.Scan(db.StrictDests(&content, &attachments, &reply)...); err != nil {
				return err
			}
			for _, text := range delivertext.Candidates(content, attachments, reply) {
				if !slices.Contains(out, text) {
					out = append(out, text)
				}
			}
		}
		return msgs.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
