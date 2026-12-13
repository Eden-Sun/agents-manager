package hookrecv

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

func hookModel(p any) *string {
	x, ok := get(p, "model")
	if !ok || x == nil {
		return nil
	}
	switch v := x.(type) {
	case string:
		return nonEmpty(strings.TrimSpace(v))
	case map[string]any:
		return trimmed(str(v, "id"))
	}
	return nil
}

func hookContextWindowSize(p any) *int64 {
	cw, ok := get(p, "context_window")
	if !ok || cw == nil {
		return nil
	}
	x, ok := get(cw, "context_window_size")
	if !ok || x == nil {
		return nil
	}
	var n int64
	switch v := x.(type) {
	case json.Number:
		parsed, err := strconv.ParseInt(v.String(), 10, 64)
		if err != nil {
			f, ferr := v.Float64()
			if ferr != nil || f != math.Trunc(f) {
				return nil
			}
			parsed = int64(f)
		}
		n = parsed
	case float64:
		if v != math.Trunc(v) {
			return nil
		}
		n = int64(v)
	default:
		return nil
	}
	if n <= 0 {
		return nil
	}
	return &n
}

func withModelInfo(k HookKind, p any) HookKind {
	k.Model = hookModel(p)
	k.ContextWindowSize = hookContextWindowSize(p)
	return k
}
