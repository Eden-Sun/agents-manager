package projects

import (
	"database/sql"
	"encoding/json"
	"io"
	"strings"
	"time"
)

func nullStr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	s := n.String
	return &s
}

func nullInt(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func decodeKeepNumbers(raw string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return v, true
}

func jsonOrNull(raw string) any {
	v, ok := decodeKeepNumbers(raw)
	if !ok {
		return nil
	}
	return v
}

func spanMS(from, to string) (int64, bool) {
	a, err := time.Parse(time.RFC3339Nano, from)
	if err != nil {
		return 0, false
	}
	b, err := time.Parse(time.RFC3339Nano, to)
	if err != nil {
		return 0, false
	}
	ms := b.Sub(a).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	return ms, true
}
