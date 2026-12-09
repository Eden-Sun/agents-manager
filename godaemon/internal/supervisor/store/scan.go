package store

import (
	"database/sql"
	"reflect"
)

func scanSupervisor(rows *sql.Rows) (*Supervisor, error) {
	return scanStruct[Supervisor](rows)
}

func scanStruct[T any](rows *sql.Rows) (*T, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	v := new(T)
	rv := reflect.ValueOf(v).Elem()
	rt := rv.Type()
	byName := make(map[string]int, rt.NumField())
	for i := 0; i < rt.NumField(); i++ {
		if tag := rt.Field(i).Tag.Get("db"); tag != "" {
			byName[tag] = i
		}
	}
	ptrs := make([]any, len(cols))
	var discard any
	for i, c := range cols {
		if f, ok := byName[c]; ok {
			ptrs[i] = rv.Field(f).Addr().Interface()
		} else {
			ptrs[i] = &discard
		}
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	return v, nil
}
