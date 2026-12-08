package classify

import (
	"encoding/json"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func parseValue(line string) (any, bool) {
	v, err := serdejson.DecodeAny(line)
	return v, err == nil
}

func member(v any, key string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return m[key]
}

func pointer(v any, keys ...string) any {
	for _, k := range keys {
		v = member(v, k)
	}
	return v
}

func str(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func boolean(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

func i64(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	x, err := strconv.ParseInt(n.String(), 10, 64)
	return x, err == nil
}

func u64(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	x, err := strconv.ParseUint(n.String(), 10, 64)
	return x, err == nil
}

func optI64(v any) *int64 {
	x, ok := i64(v)
	if !ok {
		return nil
	}
	return &x
}
