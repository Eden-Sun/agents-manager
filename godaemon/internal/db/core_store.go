package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

type Row map[string]any

var coreTables = map[string]bool{
	"bots":          true,
	"runs":          true,
	"turns":         true,
	"messages":      true,
	"conversations": true,
}

var (
	ErrNotCoreTable    = errors.New("不是 shadow 核心表")
	ErrNotShadowHandle = errors.New("CoreStore 只能包 db.OpenShadowRW 開出的寫池")
)

type CoreStore struct {
	conn *sql.DB
}

func NewCoreStore(conn *sql.DB) (*CoreStore, error) {
	if !IsShadow(conn) {
		return nil, ErrNotShadowHandle
	}
	return &CoreStore{conn: conn}, nil
}

func (s *CoreStore) Insert(ctx context.Context, table string, row Row) error {
	if err := checkCoreTable(table); err != nil {
		return err
	}
	if _, ok := row["id"]; !ok {
		return fmt.Errorf("insert %s：缺少 id", table)
	}
	cols, args := sortedColumns(row)
	marks := strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",")
	stmt := "INSERT INTO " + quoteIdent(table) + " (" + quoteIdents(cols) + ") VALUES (" + marks + ")"
	return WithWriteTx(ctx, s.conn, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
			return fmt.Errorf("insert %s：%w", table, err)
		}
		return nil
	})
}

func (s *CoreStore) Get(ctx context.Context, table, id string) (Row, bool, error) {
	if err := checkCoreTable(table); err != nil {
		return nil, false, err
	}
	rows, err := s.conn.QueryContext(ctx, "SELECT * FROM "+quoteIdent(table)+" WHERE id = ?", id)
	if err != nil {
		return nil, false, fmt.Errorf("get %s：%w", table, err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, false, rows.Err()
	}
	names, err := rows.Columns()
	if err != nil {
		return nil, false, fmt.Errorf("get %s：%w", table, err)
	}
	vals := make([]any, len(names))
	ptrs := make([]any, len(names))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, false, fmt.Errorf("get %s：%w", table, err)
	}
	out := make(Row, len(names))
	for i, n := range names {
		out[n] = vals[i]
	}
	return out, true, nil
}

func (s *CoreStore) Update(ctx context.Context, table, id string, row Row) (bool, error) {
	if err := checkCoreTable(table); err != nil {
		return false, err
	}
	if _, ok := row["id"]; ok {
		return false, fmt.Errorf("update %s：id 不可改", table)
	}
	if len(row) == 0 {
		return false, fmt.Errorf("update %s：沒有要寫的欄位", table)
	}
	cols, args := sortedColumns(row)
	sets := make([]string, len(cols))
	for i, c := range cols {
		sets[i] = quoteIdent(c) + " = ?"
	}
	stmt := "UPDATE " + quoteIdent(table) + " SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	args = append(args, id)
	var changed int64
	err := WithWriteTx(ctx, s.conn, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, stmt, args...)
		if err != nil {
			return fmt.Errorf("update %s：%w", table, err)
		}
		changed, err = res.RowsAffected()
		return err
	})
	return changed > 0, err
}

func (s *CoreStore) Delete(ctx context.Context, table, id string) (bool, error) {
	if err := checkCoreTable(table); err != nil {
		return false, err
	}
	var changed int64
	err := WithWriteTx(ctx, s.conn, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM "+quoteIdent(table)+" WHERE id = ?", id)
		if err != nil {
			return fmt.Errorf("delete %s：%w", table, err)
		}
		changed, err = res.RowsAffected()
		return err
	})
	return changed > 0, err
}

func checkCoreTable(table string) error {
	if !coreTables[table] {
		return fmt.Errorf("%w：%s", ErrNotCoreTable, table)
	}
	return nil
}

func sortedColumns(row Row) ([]string, []any) {
	cols := make([]string, 0, len(row))
	for c := range row {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	args := make([]any, len(cols))
	for i, c := range cols {
		args[i] = row[c]
	}
	return cols, args
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func quoteIdents(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = quoteIdent(n)
	}
	return strings.Join(q, ", ")
}
