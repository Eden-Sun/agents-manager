package relay

import (
	"context"
	"database/sql"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func scanOne(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
		return false, err
	}
	return true, rows.Err()
}

func exists(ctx context.Context, q db.CoreConn, stmt string, args ...any) (bool, error) {
	var n int64
	if _, err := scanOne(ctx, q, stmt, args, &n); err != nil {
		return false, err
	}
	return n != 0, nil
}

func optString(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*string, error) {
	var s sql.NullString
	found, err := scanOne(ctx, q, stmt, args, &s)
	if err != nil || !found || !s.Valid {
		return nil, err
	}
	v := s.String
	return &v, nil
}

func strings1(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(db.StrictDests(&s)...); err != nil {
			return nil, err
		}
		if s.Valid {
			out = append(out, s.String)
		}
	}
	return out, rows.Err()
}

func execN(ctx context.Context, q db.CoreConn, stmt string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func nullable(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func (d *Deps) read(fn func(q db.CoreConn) error) error { return d.Store.Read(fn) }

func (d *Deps) write(ctx context.Context, fn func(q db.CoreConn) error) error {
	return d.Store.Write(ctx, fn)
}
