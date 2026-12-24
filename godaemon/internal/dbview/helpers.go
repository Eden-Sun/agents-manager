package dbview

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type RowScanner interface {
	Scan(dest ...any) error
}

func NullStr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	s := n.String
	return &s
}

func NullInt(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func DecodeKeepNumbers(raw string) (any, bool) {
	v, err := serdejson.DecodeAny(raw)
	return v, err == nil
}

func JSONOrNull(raw string) any {
	v, ok := DecodeKeepNumbers(raw)
	if !ok {
		return nil
	}
	normalized, err := serdejson.MarshalSorted(v)
	if err != nil {
		return nil
	}
	return json.RawMessage(normalized)
}

const ForkRunKey = "fork_run_id"

func RunnerValue(raw sql.NullString) any {
	if !raw.Valid {
		return nil
	}
	v, ok := DecodeKeepNumbers(raw.String)
	if !ok {
		return nil
	}
	if m, isMap := v.(map[string]any); isMap {
		delete(m, ForkRunKey)
	}
	normalized, err := serdejson.MarshalSorted(v)
	if err != nil {
		return nil
	}
	return json.RawMessage(normalized)
}

func SpanMS(from, to string) (int64, bool) {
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
