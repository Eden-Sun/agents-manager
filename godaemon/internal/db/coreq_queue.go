package db

import (
	"context"
	"fmt"
)

const LocalHost = "local"

func BotHandedOffTo(ctx context.Context, q CoreConn, botID string) (*string, error) {
	var to *string
	if _, err := scanOne(ctx, q, "SELECT p.handed_off_to FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?", []any{botID}, strictDests(&to)...); err != nil {
		return nil, err
	}
	return to, nil
}

func EnsureConversationID(ctx context.Context, s *CoreStore, botID string) (string, error) {
	lookup := func(q CoreConn) (*string, error) {
		return scalarString(ctx, q, "SELECT id FROM conversations WHERE bot_id = ?", botID)
	}
	var id *string
	if err := s.Read(func(q CoreConn) error {
		var err error
		id, err = lookup(q)
		return err
	}); err != nil {
		return "", err
	}
	if id != nil {
		return *id, nil
	}
	if err := s.Write(ctx, func(q CoreConn) error {
		if _, err := q.ExecContext(ctx, "INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?) ON CONFLICT(bot_id) DO NOTHING", NewULID(), botID, Now()); err != nil {
			return err
		}
		var err error
		id, err = lookup(q)
		return err
	}); err != nil {
		return "", err
	}
	if id == nil {
		return "", fmt.Errorf("conversation of bot %s not found", botID)
	}
	return *id, nil
}
