package store

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const selectLiveBots = `SELECT * FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at`

func LiveBots(ctx context.Context, s *db.CoreStore) ([]db.Bot, error) {
	var out []db.Bot
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = queryAll[db.Bot](ctx, q, selectLiveBots)
		return err
	})
	return out, err
}

func DeliveryCriticalAnywhere(ctx context.Context, s *db.CoreStore) (bool, error) {
	var hit bool
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, deliveryCriticalAnywhereSQL())
		if err != nil {
			return err
		}
		defer rows.Close()
		hit = rows.Next()
		return rows.Err()
	})
	return hit, err
}

func DeliveryCriticalForBot(ctx context.Context, s *db.CoreStore, botID string) (*string, error) {
	var turn *string
	err := s.Read(func(q db.CoreConn) error {
		var err error
		turn, err = optionalString(ctx, q, deliveryCriticalForBotSQL(), botID)
		return err
	})
	return turn, err
}
