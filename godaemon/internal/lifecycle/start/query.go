package start

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type dbConn = db.CoreConn

func scanRow(ctx context.Context, q dbConn, stmt string, args []any, dest ...any) (bool, error) {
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
	return true, rows.Close()
}

func (s *Service) queryRow(ctx context.Context, stmt string, args []any, dest ...any) (found bool, err error) {
	err = s.read(func(q dbConn) error {
		found, err = scanRow(ctx, q, stmt, args, dest...)
		return err
	})
	return found, err
}

func (s *Service) queryStrings(ctx context.Context, stmt string, args ...any) (out []string, err error) {
	err = s.read(func(q dbConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v sql.NullString
			if err := rows.Scan(db.StrictDests(&v)...); err != nil {
				return err
			}
			if !v.Valid {
				return errors.New("unexpected NULL")
			}
			out = append(out, v.String)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) exec(ctx context.Context, stmt string, args ...any) (n int64, err error) {
	err = s.write(ctx, func(q dbConn) error {
		res, err := q.ExecContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func orNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
