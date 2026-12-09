package runner

import (
	"encoding/json"
	"math"
)

func uintField(obj map[string]any, key string) (uint64, bool) {
	switch n := obj[key].(type) {
	case json.Number:
		var v uint64
		if err := json.Unmarshal([]byte(n.String()), &v); err != nil {
			return 0, false
		}
		return v, true
	case float64:
		if n < 0 || n != math.Trunc(n) || n >= 1<<64 {
			return 0, false
		}
		return uint64(n), true
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case int64:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case uint64:
		return n, true
	}
	return 0, false
}
