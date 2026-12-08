package messages

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type NewMessage struct {
	ConversationID string
	TurnID         *string
	Role           string
	Content        string
	Source         string
	Incomplete     bool
	Snapshot       *string
	RelayFrom      *string
}

func InsertTx(ctx context.Context, q db.CoreConn, m NewMessage) (db.Message, error) {
	id := db.NewULID()
	now := db.Now()
	incomplete := 0
	if m.Incomplete {
		incomplete = 1
	}
	if _, err := q.ExecContext(ctx,
		"INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, terminal_snapshot, relay_from, created_at) VALUES (?,?,?,?,?,?,?,?,?,?)",
		id, m.ConversationID, m.TurnID, m.Role, m.Content, m.Source, incomplete, m.Snapshot, m.RelayFrom, now,
	); err != nil {
		return db.Message{}, err
	}
	return fetchExisting(ctx, q, id)
}

func fetchExisting(ctx context.Context, q db.CoreConn, id string) (db.Message, error) {
	m, err := db.Fetch[db.Message](ctx, q, id)
	if err != nil {
		return db.Message{}, err
	}
	if m == nil {
		return db.Message{}, fmt.Errorf("message %s not found", id)
	}
	return *m, nil
}

func MarkRelayTurn(ctx context.Context, q db.CoreConn, messageID string, turn *ports.TurnID) error {
	if turn == nil {
		return nil
	}
	_, err := q.ExecContext(ctx, "UPDATE messages SET relay_turn_id = ? WHERE id = ?", *turn, messageID)
	return err
}

func (s *Service) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	payload := map[string]any{"bot_id": bot, "message": WireMessage(m)}
	if err := s.d.Bus.Emit(ctx, eventbus.KindMessageAdded, payload); err != nil {
		slog.Warn("message_added not emitted", "message", m.ID, "error", err)
	}
}

func conversationOwner(ctx context.Context, q db.CoreConn, conversationID string) (ports.BotID, error) {
	c, err := db.Fetch[db.Conversation](ctx, q, conversationID)
	if err != nil {
		return "", err
	}
	if c == nil {
		return "", fmt.Errorf("conversation %s has no owner", conversationID)
	}
	return c.BotID, nil
}

func (s *Service) Insert(ctx context.Context, m NewMessage) (db.Message, error) {
	var bot ports.BotID
	var out db.Message
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		var err error
		if bot, err = conversationOwner(ctx, q, m.ConversationID); err != nil {
			return err
		}
		if s.afterOwnerRead != nil {
			s.afterOwnerRead(m.ConversationID)
		}
		out, err = InsertTx(ctx, q, m)
		return err
	})
	if err != nil {
		return db.Message{}, err
	}
	s.EmitMessageAdded(ctx, bot, out)
	return out, nil
}

func (s *Service) InsertIdempotent(ctx context.Context, conversationID, role, content, source, id string) (db.Message, error) {
	var bot ports.BotID
	var out db.Message
	var inserted bool
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		var err error
		if bot, err = conversationOwner(ctx, q, conversationID); err != nil {
			return err
		}
		existing, err := db.Fetch[db.Message](ctx, q, id)
		if err != nil {
			return err
		}
		if existing != nil {
			out = *existing
			return nil
		}
		res, err := q.ExecContext(ctx,
			"INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at) VALUES (?,?,NULL,?,?,?,0,?) ON CONFLICT(id) DO NOTHING",
			id, conversationID, role, content, source, db.Now(),
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		inserted = n > 0
		out, err = fetchExisting(ctx, q, id)
		return err
	})
	if err != nil {
		return db.Message{}, err
	}
	if inserted {
		s.EmitMessageAdded(ctx, bot, out)
	}
	return out, nil
}
