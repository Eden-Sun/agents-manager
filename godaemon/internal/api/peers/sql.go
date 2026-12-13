package peers

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	sqlSharedBots        = "SELECT bot_id FROM shared_bots"
	sqlOpenRequests      = "SELECT count(*) FROM relay_requests WHERE to_bot_id=? AND state IN ('pending','delivered')"
	sqlActiveTrackHolder = "SELECT r.to_bot_id FROM relay_requests r JOIN bots b ON b.id = r.to_bot_id " +
		"WHERE r.track=? AND b.project_id=? AND r.state IN ('pending','delivered') " +
		"AND (? IS NULL OR (r.to_bot_id<>? AND r.from_bot_id<>?)) ORDER BY r.created_at DESC LIMIT 1"
	sqlBotName               = "SELECT name FROM bots WHERE id=?"
	sqlLastRequestTrack      = "SELECT track FROM relay_requests WHERE to_bot_id=? ORDER BY created_at DESC LIMIT 1"
	sqlLatestNativeSessionID = `SELECT native_session_id FROM runs
          WHERE bot_id = ? AND native_session_id IS NOT NULL
          ORDER BY (transcript_path IS NULL), started_at DESC, rowid DESC LIMIT 1`
)

func queryAll[T any](ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(db.StrictDests(&v)...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func queryOne[T any](ctx context.Context, s *db.CoreStore, stmt string, args ...any) (*T, error) {
	var rows []T
	err := s.Read(func(q db.CoreConn) error {
		var err error
		rows, err = queryAll[T](ctx, q, stmt, args...)
		return err
	})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func read[T any](s *db.CoreStore, fn func(q db.CoreConn) (T, error)) (T, error) {
	var out T
	err := s.Read(func(q db.CoreConn) error {
		var err error
		out, err = fn(q)
		return err
	})
	return out, err
}
