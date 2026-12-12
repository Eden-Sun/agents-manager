package turncost

import (
	"context"
	"database/sql"
	"fmt"
)

type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type row struct {
	vals []any
	next int
	err  error
}

func sqliteType(v any) string {
	switch v.(type) {
	case int64:
		return "INTEGER"
	case float64:
		return "REAL"
	case string:
		return "TEXT"
	case []byte:
		return "BLOB"
	}
	return fmt.Sprintf("%T", v)
}

func decode[T any](r *row, rustType, sqlType string) (T, bool) {
	var zero T
	if r.err != nil {
		return zero, false
	}
	i := r.next
	r.next++
	if i >= len(r.vals) {
		r.err = fmt.Errorf("column index out of bounds: the len is %d, but the index is %d", len(r.vals), i)
		return zero, false
	}
	if r.vals[i] == nil {
		return zero, false
	}
	v, ok := r.vals[i].(T)
	if !ok {
		r.err = fmt.Errorf("error occurred while decoding column %d: mismatched types; Rust type `%s` (as SQL type `%s`) is not compatible with SQL type `%s`", i, rustType, sqlType, sqliteType(r.vals[i]))
	}
	return v, ok
}

func (r *row) i64() int64 {
	v, _ := decode[int64](r, "i64", "INTEGER")
	return v
}

func (r *row) boolean() bool {
	v, _ := decode[int64](r, "bool", "BOOLEAN")
	return v != 0
}

func (r *row) str() string {
	v, _ := decode[string](r, "alloc::string::String", "TEXT")
	return v
}

func (r *row) optI64() *int64 {
	v, ok := decode[int64](r, "core::option::Option<i64>", "INTEGER")
	if !ok {
		return nil
	}
	return &v
}

func (r *row) optStr() *string {
	v, ok := decode[string](r, "core::option::Option<alloc::string::String>", "TEXT")
	if !ok {
		return nil
	}
	return &v
}

func query[T any](ctx context.Context, q Queryer, limit int, stmt string, args []any, scan func(*row) T) ([]T, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []T{}
	for rows.Next() {
		r := &row{vals: make([]any, len(cols))}
		ptrs := make([]any, len(cols))
		for i := range r.vals {
			ptrs[i] = &r.vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		v := scan(r)
		if r.err != nil {
			return nil, r.err
		}
		out = append(out, v)
		if limit > 0 && len(out) == limit {
			return out, nil
		}
	}
	return out, rows.Err()
}

func queryAll[T any](ctx context.Context, q Queryer, stmt string, args []any, scan func(*row) T) ([]T, error) {
	return query(ctx, q, 0, stmt, args, scan)
}

func queryOptional[T any](ctx context.Context, q Queryer, stmt string, args []any, scan func(*row) T) (*T, error) {
	out, err := query(ctx, q, 1, stmt, args, scan)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return &out[0], nil
}

func queryOne[T any](ctx context.Context, q Queryer, stmt string, args []any, scan func(*row) T) (T, error) {
	v, err := queryOptional(ctx, q, stmt, args, scan)
	if err != nil {
		var zero T
		return zero, err
	}
	if v == nil {
		var zero T
		return zero, fmt.Errorf("no rows returned by a query that expected to return at least one row")
	}
	return *v, nil
}
