package db

import (
	"context"
	"database/sql"
)

func ScheduleUpdateRestart(ctx context.Context, s *CoreStore, botIDs []string) ([]string, error) {
	var added []string
	for _, id := range botIDs {
		var n int64
		err := s.Write(ctx, func(q CoreConn) error {
			var err error
			n, err = execN(ctx, q,
				"INSERT OR IGNORE INTO bot_update_restart (bot_id, requested_at) SELECT id, ? FROM bots WHERE id = ? AND deleted_at IS NULL",
				Now(), id)
			return err
		})
		if err != nil {
			return nil, err
		}
		if n > 0 {
			added = append(added, id)
		}
	}
	return added, nil
}

func CancelUpdateRestart(ctx context.Context, s *CoreStore, botIDs []string) error {
	if len(botIDs) == 0 {
		return s.Write(ctx, func(q CoreConn) error {
			_, err := execN(ctx, q, "DELETE FROM bot_update_restart")
			return err
		})
	}
	for _, id := range botIDs {
		if _, err := ClearUpdateRestart(ctx, s, id); err != nil {
			return err
		}
	}
	return nil
}

func ClearUpdateRestart(ctx context.Context, s *CoreStore, botID string) (bool, error) {
	var cleared bool
	err := s.Write(ctx, func(q CoreConn) error {
		n, err := execN(ctx, q, "DELETE FROM bot_update_restart WHERE bot_id = ?", botID)
		cleared = n > 0
		return err
	})
	return cleared, err
}

func IsUpdateRestartScheduled(ctx context.Context, q CoreConn, botID string) (bool, error) {
	return scanExists(ctx, q, "SELECT EXISTS(SELECT 1 FROM bot_update_restart WHERE bot_id = ?)", botID)
}

func ListUpdateRestart(ctx context.Context, q CoreConn) ([]string, error) {
	var out []string
	err := scanEach(ctx, q,
		"SELECT u.bot_id FROM bot_update_restart u JOIN bots b ON b.id = u.bot_id WHERE b.deleted_at IS NULL ORDER BY u.requested_at, u.bot_id",
		nil, func(r *sql.Rows) error {
			var id string
			if err := r.Scan(strictDests(&id)...); err != nil {
				return err
			}
			out = append(out, id)
			return nil
		})
	return out, err
}
