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

const (
	sqlTurnUserMessages = "SELECT content, attachments_json, reply_quote_json FROM messages WHERE turn_id = ? AND role = 'user' ORDER BY created_at"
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
			if err := rows.Scan(&m.content, &att, &rep); err != nil {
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
			if err := prompt.Scan(&delivered); err != nil {
				prompt.Close()
				return err
			}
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

type StoreState struct {
	Store *db.CoreStore
}

var _ State = StoreState{}

func (s StoreState) InFlightTurn(ctx context.Context, run ports.RunID) (*db.Turn, error) {
	var turn *db.Turn
	err := s.Store.Read(func(q db.CoreConn) (err error) {
		turn, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return turn, err
}

func (s StoreState) Run(ctx context.Context, run ports.RunID) (*db.Run, error) {
	var out *db.Run
	err := s.Store.Read(func(q db.CoreConn) (err error) {
		out, err = db.Fetch[db.Run](ctx, q, run)
		return err
	})
	return out, err
}

func (s StoreState) Bot(ctx context.Context, bot ports.BotID) (*db.Bot, error) {
	var out *db.Bot
	err := s.Store.Read(func(q db.CoreConn) (err error) {
		out, err = db.Fetch[db.Bot](ctx, q, bot)
		return err
	})
	return out, err
}

func (s StoreState) EchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return TurnEchoTexts(ctx, s.Store, turn)
}
