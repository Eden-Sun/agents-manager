package codexrollout

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func decodeJSON(line string) (any, bool) {
	v, err := serdejson.DecodeAny(line)
	if err != nil {
		return nil, false
	}
	return v, true
}

func jsonAt(v any, keys ...string) (any, bool) {
	cur := v
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[k]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func jsonString(v any, keys ...string) (string, bool) {
	x, ok := jsonAt(v, keys...)
	if !ok {
		return "", false
	}
	s, ok := x.(string)
	return s, ok
}

func jsonInt64(v any, keys ...string) (int64, bool) {
	x, ok := jsonAt(v, keys...)
	if !ok {
		return 0, false
	}
	n, ok := x.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

func jsonUint64(v any, keys ...string) (uint64, bool) {
	x, ok := jsonAt(v, keys...)
	if !ok {
		return 0, false
	}
	n, ok := x.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := jsonNumberToUint64(n)
	return u, err == nil
}

func jsonNumberToUint64(n json.Number) (uint64, error) {
	s := n.String()
	if strings.HasPrefix(s, "-") {
		i, err := n.Int64()
		if err != nil || i < 0 {
			return 0, errNegativeUint
		}
		return uint64(i), nil
	}
	var u uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, errInvalidUint
		}
		d := uint64(c - '0')
		if u > (^uint64(0)-d)/10 {
			return 0, errInvalidUint
		}
		u = u*10 + d
	}
	if len(s) == 0 {
		return 0, errInvalidUint
	}
	return u, nil
}

type uintParseErr string

func (e uintParseErr) Error() string { return string(e) }

const (
	errNegativeUint uintParseErr = "negative uint"
	errInvalidUint  uintParseErr = "invalid uint"
)

func jsonArray(v any, keys ...string) ([]any, bool) {
	x, ok := jsonAt(v, keys...)
	if !ok {
		return nil, false
	}
	arr, ok := x.([]any)
	return arr, ok
}

func jsonTimestamp(v any) (rstime.Time, bool) {
	ts, ok := jsonString(v, "timestamp")
	if !ok {
		return rstime.Time{}, false
	}
	return rstime.ParseRFC3339(ts)
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	if strings.HasSuffix(s, "\n") {
		s = s[:len(s)-1]
		s = strings.TrimSuffix(s, "\r")
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

func lossyUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "\ufffd")
}
