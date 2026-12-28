package poller

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/delivertext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	sqlTurnUserMessages = "SELECT " + db.UserTextSQL("") + ", attachments_json, reply_quote_json FROM messages WHERE turn_id = ? AND " + db.UserSideSQL("") + " ORDER BY created_at"
	sqlTurnPromptText   = "SELECT prompt_text FROM turns WHERE id = ?"
)

func TurnEchoTexts(ctx context.Context, store *db.CoreStore, turnID ports.TurnID) ([]string, error) {
	var out []string
	err := store.Read(func(q db.CoreConn) error {
		type userMessage struct {
			content     string
			attachments *string
			reply       *string
		}
		rows, err := q.QueryContext(ctx, sqlTurnUserMessages, turnID)
		if err != nil {
			return err
		}
		var msgs []userMessage
		for rows.Next() {
			var m userMessage
			var att, rep sql.NullString
			if err := rows.Scan(db.StrictDests(&m.content, &att, &rep)...); err != nil {
				rows.Close()
				return err
			}
			if att.Valid {
				m.attachments = &att.String
			}
			if rep.Valid {
				m.reply = &rep.String
			}
			msgs = append(msgs, m)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		prompt, err := q.QueryContext(ctx, sqlTurnPromptText, turnID)
		if err != nil {
			return err
		}
		var delivered sql.NullString
		if prompt.Next() {
			if err := prompt.Scan(db.StrictDests(&delivered)...); err != nil {
				prompt.Close()
				return err
			}
		} else if err := prompt.Err(); err != nil {
			return err
		}
		if err := prompt.Close(); err != nil {
			return err
		}
		if delivered.Valid && strings.TrimSpace(delivered.String) != "" {
			out = append(out, delivered.String)
		}
		for _, m := range msgs {
			for _, text := range delivertext.Candidates(m.content, m.attachments, m.reply) {
				if !slices.Contains(out, text) {
					out = append(out, text)
				}
			}
		}
		return nil
	})
	return out, err
}
