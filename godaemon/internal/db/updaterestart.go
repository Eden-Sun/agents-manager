package db

import (
	"context"
	"database/sql"
)

func ScheduleUpdateRestart(ctx context.Context, s *CoreStore, botIDs []string) ([]string, error) {
	var added []string
	err := s.Write(ctx, func(q CoreConn) error {
		added = nil
		for _, id := range botIDs {
			n, err := execN(ctx, q,
				"INSERT OR IGNORE INTO bot_update_restart (bot_id, requested_at) SELECT id, ? FROM bots WHERE id = ? AND deleted_at IS NULL",
				Now(), id)
			if err != nil {
				return err
			}
			if n > 0 {
				added = append(added, id)
			}
		}
		return nil
	})
	return added, err
}

func CancelUpdateRestart(ctx context.Context, s *CoreStore, botIDs []string) error {
	return s.Write(ctx, func(q CoreConn) error {
		if len(botIDs) == 0 {
			_, err := execN(ctx, q, "DELETE FROM bot_update_restart")
			return err
		}
		for _, id := range botIDs {
			if _, err := ClearUpdateRestartOn(ctx, q, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func ClearUpdateRestart(ctx context.Context, s *CoreStore, botID string) (bool, error) {
	var cleared bool
	err := s.Write(ctx, func(q CoreConn) error {
		ok, err := ClearUpdateRestartOn(ctx, q, botID)
		cleared = ok
		return err
	})
	return cleared, err
}

func ClearUpdateRestartOn(ctx context.Context, q CoreConn, botID string) (bool, error) {
	n, err := execN(ctx, q, "DELETE FROM bot_update_restart WHERE bot_id = ?", botID)
	return n > 0, err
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
			if err := r.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
			return nil
		})
	return out, err
}
