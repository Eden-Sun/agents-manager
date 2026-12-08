package runaux

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Model = map[string]any

func lookup(v any, key string) (any, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	x, ok := m[key]
	return x, ok
}

func strAt(v any, key string) (string, bool) {
	x, ok := lookup(v, key)
	if !ok {
		return "", false
	}
	s, ok := x.(string)
	return s, ok
}

func strOrEmpty(v any, key string) string {
	s, _ := strAt(v, key)
	return s
}

func boolAt(v any, key string) (bool, bool) {
	x, ok := lookup(v, key)
	if !ok {
		return false, false
	}
	b, ok := x.(bool)
	return b, ok
}

func listAt(v any, key string) ([]any, bool) {
	x, ok := lookup(v, key)
	if !ok {
		return nil, false
	}
	l, ok := x.([]any)
	return l, ok
}

func strOrNil(s string, ok bool) any {
	if !ok {
		return nil
	}
	return s
}

func rustLines(text string) []string {
	if text == "" {
		return nil
	}
	parts := strings.Split(text, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func u64Of(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	return parseU64(string(n))
}

func decodeJSON(text string) (any, bool) {
	v, err := serdejson.DecodeAny(text)
	return v, err == nil
}

func encodeJSON(v any) (string, error) {
	s, err := serdejson.MarshalSortedString(v)
	if err != nil {
		return "", fmt.Errorf("encode json: %w", err)
	}
	return s, nil
}

func parseU64(s string) (uint64, bool) {
	u, err := strconv.ParseUint(s, 10, 64)
	return u, err == nil
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asList(v any) ([]any, bool) {
	l, ok := v.([]any)
	return l, ok
}
