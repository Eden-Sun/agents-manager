package db

import (
	"context"
	"database/sql"
	"errors"
)

var errNoRow = errors.New("查詢無結果")

func scanOne(ctx context.Context, q CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(dest...); err != nil {
		return false, err
	}
	return true, nil
}

func scanInt(ctx context.Context, q CoreConn, query string, args ...any) (int64, error) {
	var n int64
	ok, err := scanOne(ctx, q, query, args, StrictDests(&n)...)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, errNoRow
	}
	return n, nil
}

func scanExists(ctx context.Context, q CoreConn, query string, args ...any) (bool, error) {
	n, err := scanInt(ctx, q, query, args...)
	return n != 0, err
}

func scanEach(ctx context.Context, q CoreConn, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func execN(ctx context.Context, q CoreConn, query string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
