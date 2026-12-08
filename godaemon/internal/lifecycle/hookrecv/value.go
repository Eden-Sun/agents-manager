package hookrecv

import (
	"encoding/json"
	"strconv"
	"strings"
)

func get(v any, key string) (any, bool) {
	o, _ := v.(map[string]any)
	x, ok := o[key]
	return x, ok
}

func str(v any, key string) *string {
	x, _ := get(v, key)
	if s, ok := x.(string); ok {
		return &s
	}
	return nil
}

func text(v any, key string) string {
	if s := str(v, key); s != nil {
		return *s
	}
	return ""
}

func trimmed(s *string) *string {
	if s == nil {
		return nil
	}
	return nonEmpty(strings.TrimSpace(*s))
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func or(a, b *string) *string {
	if a != nil {
		return a
	}
	return b
}

func firstOf(v any, keys ...string) (any, bool) {
	for _, k := range keys {
		if x, ok := get(v, k); ok {
			return x, true
		}
	}
	return nil, false
}

func boolAt(v any, keys ...string) (value, ok bool) {
	x, _ := firstOf(v, keys...)
	value, ok = x.(bool)
	return value, ok
}

func uintValue(x any) (uint64, bool) {
	n, ok := x.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(n.String(), 10, 64)
	return u, err == nil
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	out := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i := range out {
		out[i] = strings.TrimSuffix(out[i], "\r")
	}
	return out
}
