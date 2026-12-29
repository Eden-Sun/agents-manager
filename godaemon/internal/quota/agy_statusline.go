package quota

import (
	"encoding/json"
	"strconv"
	"strings"
)

func AgyKnownBucket(name string) bool {
	switch name {
	case AgyGeminiBucket, AgyGeminiWeeklyBucket, AgyClaudeGPTBucket, AgyClaudeGPTWeeklyBucket:
		return true
	}
	return false
}

func AgyStatuslineBucket(model map[string]any) (string, bool) {
	name, ok := model["quota_bucket"].(string)
	name = strings.TrimSpace(name)
	if !ok || !AgyKnownBucket(name) {
		return "", false
	}
	return name, true
}

func fraction(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		return f, err == nil
	}
	return 0, false
}

func AgyStatuslineWindow(bucket string, quota map[string]any) (*Window, bool) {
	if !AgyKnownBucket(bucket) {
		return nil, false
	}
	entry, ok := quota[bucket].(map[string]any)
	if !ok {
		return nil, false
	}
	left, ok := fraction(entry["remaining_fraction"])
	if !ok || left < 0 || left > 1 {
		return nil, false
	}
	w := &Window{UsedPct: (1 - left) * 100}
	if reset, ok := entry["reset_time"].(string); ok && strings.TrimSpace(reset) != "" {
		w.ResetsAt = &reset
	}
	return w, true
}

func PoolViewWithBucket(kind string, model, bucket *string, q *Quota) Quota {
	if kind != "agy" || bucket == nil || !AgyKnownBucket(*bucket) {
		return PoolView(kind, model, q)
	}
	switch *bucket {
	case AgyClaudeGPTBucket, AgyClaudeGPTWeeklyBucket:
		return claudeGPTView(q)
	}
	return *q
}
