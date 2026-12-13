package maint

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TryRequesterBotID(ctx context.Context, s *db.CoreStore, owner string) (*string, error) {
	var out *string
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM bots WHERE id = ? AND deleted_at IS NULL", owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			out = &id
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
