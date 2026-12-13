package db

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"unicode/utf8"
)

var ErrColumnDecode = errors.New("欄位的儲存類型或內容與宣告不符")

func decodeText(src any) (string, error) {
	s, ok := src.(string)
	if !ok {
		return "", mismatched(src, "TEXT")
	}
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%w：TEXT 不是合法 UTF-8", ErrColumnDecode)
	}
	return s, nil
}

func decodeInteger(src any) (int64, error) {
	n, ok := src.(int64)
	if !ok {
		return 0, mismatched(src, "INTEGER")
	}
	return n, nil
}

func decodeReal(src any) (float64, error) {
	f, ok := src.(float64)
	if !ok {
		return 0, mismatched(src, "REAL")
	}
	return f, nil
}

func mismatched(src any, want string) error {
	got := fmt.Sprintf("%T", src)
	switch src.(type) {
	case string:
		got = "TEXT"
	case []byte:
		got = "BLOB"
	case int64:
		got = "INTEGER"
	case float64:
		got = "REAL"
	}
	return fmt.Errorf("%w：要 %s，存的是 %s", ErrColumnDecode, want, got)
}

type strictCell struct{ dest any }

func assign[T any](dest *T, src any, decode func(any) (T, error)) error {
	var v T
	if src != nil {
		var err error
		if v, err = decode(src); err != nil {
			return err
		}
	}
	*dest = v
	return nil
}

func assignOption[T any](dest **T, src any, decode func(any) (T, error)) error {
	if src == nil {
		*dest = nil
		return nil
	}
	v, err := decode(src)
	if err != nil {
		return err
	}
	*dest = &v
	return nil
}

func decodeBool(src any) (bool, error) {
	n, err := decodeInteger(src)
	return n != 0, err
}

func (c *strictCell) Scan(src any) error {
	switch d := c.dest.(type) {
	case *string:
		return assign(d, src, decodeText)
	case **string:
		return assignOption(d, src, decodeText)
	case *int64:
		return assign(d, src, decodeInteger)
	case **int64:
		return assignOption(d, src, decodeInteger)
	case *bool:
		return assign(d, src, decodeBool)
	case **bool:
		return assignOption(d, src, decodeBool)
	case *float64:
		return assign(d, src, decodeReal)
	case **float64:
		return assignOption(d, src, decodeReal)
	case *sql.NullString:
		d.Valid = src != nil
		return assign(&d.String, src, decodeText)
	case *sql.NullInt64:
		d.Valid = src != nil
		return assign(&d.Int64, src, decodeInteger)
	case *sql.NullBool:
		d.Valid = src != nil
		return assign(&d.Bool, src, decodeBool)
	}
	return fmt.Errorf("%w：不支援的欄位型別 %T", ErrColumnDecode, c.dest)
}

func recordDests(rv reflect.Value, fields []recordField, extra ...any) []any {
	cells := make([]strictCell, len(fields)+len(extra))
	out := make([]any, len(cells))
	for i := range cells {
		if i < len(fields) {
			cells[i].dest = rv.Field(fields[i].index).Addr().Interface()
			if fields[i].loose {
				out[i] = cells[i].dest
				continue
			}
		} else {
			cells[i].dest = extra[i-len(fields)]
		}
		out[i] = &cells[i]
	}
	return out
}

func scanRecord[T Record](rows *sql.Rows, extra ...any) (T, error) {
	var v T
	err := rows.Scan(recordDests(reflect.ValueOf(&v).Elem(), fieldsOf[T](), extra...)...)
	return v, err
}

func StrictDests(dest ...any) []any {
	out := make([]any, len(dest))
	for i, d := range dest {
		out[i] = &strictCell{dest: d}
	}
	return out
}
