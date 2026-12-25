package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	ErrNotShadowHandle = errors.New("CoreStore 只能包 db.OpenShadowRW 開出的寫池")
	ErrUnknownColumn   = errors.New("欄位不在 struct 的 db tag 裡")
	ErrStoreNotOpen    = errors.New("CoreStore 尚未開啟")
)

type CoreConn interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type Record interface {
	Table() string
}

type Row map[string]any

type CoreStore struct {
	conn    *sql.DB
	onRunUp atomic.Pointer[func(botID string)]
}

func NewCoreStore(conn *sql.DB) (*CoreStore, error) {
	if !IsShadow(conn) {
		return nil, ErrNotShadowHandle
	}
	return &CoreStore{conn: conn}, nil
}

func (s *CoreStore) open() error {
	if s == nil || s.conn == nil {
		return ErrStoreNotOpen
	}
	return nil
}

func (s *CoreStore) Read(fn func(q CoreConn) error) error {
	if err := s.open(); err != nil {
		return err
	}
	return fn(s.conn)
}

func (s *CoreStore) ReadSnapshot(ctx context.Context, fn func(q CoreConn) error) error {
	if err := s.open(); err != nil {
		return err
	}
	tx, err := s.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

func (s *CoreStore) Write(ctx context.Context, fn func(q CoreConn) error) error {
	if err := s.open(); err != nil {
		return err
	}
	var up []string
	if err := WithWriteTx(ctx, s.conn, func(tx *sql.Tx) error {
		runsUp.Store(CoreConn(tx), &up)
		defer runsUp.Delete(CoreConn(tx))
		return fn(tx)
	}); err != nil {
		return err
	}
	if tell := s.onRunUp.Load(); tell != nil {
		for _, bot := range up {
			(*tell)(bot)
		}
	}
	return nil
}

var runsUp sync.Map

func (s *CoreStore) OnRunUp(tell func(botID string)) { s.onRunUp.Store(&tell) }

func NoteRunUp(q CoreConn, botID string) {
	if v, ok := runsUp.Load(q); ok {
		up := v.(*[]string)
		*up = append(*up, botID)
	}
}

func Insert[T Record](ctx context.Context, q CoreConn, v *T) error {
	table := tableOf[T]()
	fields := writableFields(fieldsOf[T]())
	rv := reflect.ValueOf(v).Elem()
	cols := make([]string, len(fields))
	marks := make([]string, len(fields))
	args := make([]any, len(fields))
	for i, f := range fields {
		cols[i] = quoteIdent(f.name)
		marks[i] = "?"
		args[i] = rv.Field(f.index).Interface()
	}
	stmt := "INSERT INTO " + quoteIdent(table) + " (" + strings.Join(cols, ", ") + ") VALUES (" + strings.Join(marks, ", ") + ")"
	if _, err := q.ExecContext(ctx, stmt, args...); err != nil {
		return fmt.Errorf("insert %s：%w", table, err)
	}
	return nil
}

func Fetch[T Record](ctx context.Context, q CoreConn, id string) (*T, error) {
	table := tableOf[T]()
	fields := fieldsOf[T]()
	stmt := "SELECT " + selectList(fields) + " FROM " + quoteIdent(table) + " WHERE id = ?"
	rows, err := q.QueryContext(ctx, stmt, id)
	if err != nil {
		return nil, fmt.Errorf("fetch %s：%w", table, err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	v, err := scanRecord[T](rows)
	if err != nil {
		return nil, fmt.Errorf("fetch %s：%w", table, err)
	}
	return &v, nil
}

func Replace[T Record](ctx context.Context, q CoreConn, v *T) (bool, error) {
	table := tableOf[T]()
	rv := reflect.ValueOf(v).Elem()
	var sets []string
	var args []any
	var id any
	for _, f := range writableFields(fieldsOf[T]()) {
		if f.name == "id" {
			id = rv.Field(f.index).Interface()
			continue
		}
		sets = append(sets, quoteIdent(f.name)+" = ?")
		args = append(args, rv.Field(f.index).Interface())
	}
	args = append(args, id)
	return execChanged(ctx, q, table, sets, args)
}

func Patch[T Record](ctx context.Context, q CoreConn, id string, cols Row) (bool, error) {
	table := tableOf[T]()
	if len(cols) == 0 {
		return false, fmt.Errorf("patch %s：沒有要寫的欄位", table)
	}
	allowed := map[string]bool{}
	for _, f := range writableFields(fieldsOf[T]()) {
		if f.name != "id" {
			allowed[f.name] = true
		}
	}
	names := make([]string, 0, len(cols))
	for c := range cols {
		if !allowed[c] {
			return false, fmt.Errorf("patch %s：%w：%s", table, ErrUnknownColumn, c)
		}
		names = append(names, c)
	}
	sort.Strings(names)
	sets := make([]string, len(names))
	args := make([]any, 0, len(names)+1)
	for i, c := range names {
		sets[i] = quoteIdent(c) + " = ?"
		args = append(args, cols[c])
	}
	args = append(args, id)
	return execChanged(ctx, q, table, sets, args)
}

func Remove[T Record](ctx context.Context, q CoreConn, id string) (bool, error) {
	table := tableOf[T]()
	res, err := q.ExecContext(ctx, "DELETE FROM "+quoteIdent(table)+" WHERE id = ?", id)
	if err != nil {
		return false, fmt.Errorf("remove %s：%w", table, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func execChanged(ctx context.Context, q CoreConn, table string, sets []string, args []any) (bool, error) {
	stmt := "UPDATE " + quoteIdent(table) + " SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	res, err := q.ExecContext(ctx, stmt, args...)
	if err != nil {
		return false, fmt.Errorf("update %s：%w", table, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

type recordField struct {
	index int
	name  string
	rowid bool
	loose bool
}

var recordFieldCache sync.Map

func fieldsOf[T Record]() []recordField {
	t := reflect.TypeFor[T]()
	if v, ok := recordFieldCache.Load(t); ok {
		return v.([]recordField)
	}
	var out []recordField
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("db")
		if tag == "" {
			continue
		}
		name, opt, _ := strings.Cut(tag, ",")
		out = append(out, recordField{index: i, name: name, rowid: opt == "rowid", loose: opt == "loose"})
	}
	recordFieldCache.Store(t, out)
	return out
}

func writableFields(fields []recordField) []recordField {
	out := make([]recordField, 0, len(fields))
	for _, f := range fields {
		if !f.rowid {
			out = append(out, f)
		}
	}
	return out
}

func selectList(fields []recordField) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		if f.rowid {
			parts[i] = "rowid AS " + quoteIdent(f.name)
		} else {
			parts[i] = quoteIdent(f.name)
		}
	}
	return strings.Join(parts, ", ")
}

func tableOf[T Record]() string {
	var zero T
	return zero.Table()
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
