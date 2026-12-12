package muse

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	jsonSpace      = " \t\r\n"
	jsonDelimiters = jsonSpace + `"[]{},:`
)

func lookup(v any, key string) (any, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	x, ok := m[key]
	return x, ok
}

func strAt(v any, key string) (string, bool) {
	x, _ := lookup(v, key)
	s, ok := x.(string)
	return s, ok
}

func boolAt(v any, key string) (bool, bool) {
	x, _ := lookup(v, key)
	b, ok := x.(bool)
	return b, ok
}

func listAt(v any, key string) ([]any, bool) {
	x, _ := lookup(v, key)
	l, ok := x.([]any)
	return l, ok
}

func u64At(v any, key string) (uint64, bool) {
	x, _ := lookup(v, key)
	n, ok := x.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(string(n), 10, 64)
	return u, err == nil
}

func f64At(v any, key string) (float64, bool) {
	x, _ := lookup(v, key)
	n, ok := x.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := serdejson.ParseFloat(string(n))
	return f, err == nil
}

func decodeJSON(text string) (any, bool) {
	v, err := serdejson.DecodeAny(text)
	return v, err == nil
}

func decodeJSONStream(text string) []any {
	var docs []any
	for rest := strings.TrimLeft(text, jsonSpace); rest != ""; {
		n := jsonValueLen(rest)
		doc, ok := decodeJSON(rest[:n])
		if !ok {
			break
		}
		docs = append(docs, doc)
		rest = strings.TrimLeft(rest[n:], jsonSpace)
	}
	return docs
}

func jsonValueLen(s string) int {
	dec := json.NewDecoder(strings.NewReader(s))
	var raw json.RawMessage
	if dec.Decode(&raw) != nil {
		return 0
	}
	n := len(raw)
	scalar := !strings.ContainsRune(`{["`, rune(s[0]))
	if scalar && n < len(s) && !strings.ContainsRune(jsonDelimiters, rune(s[n])) {
		return 0
	}
	return n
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

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isASCIIAlnum(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func allBytes(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func takeChars(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
