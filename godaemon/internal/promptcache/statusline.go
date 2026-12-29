package promptcache

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const ContextUnknownKey = "_agm_context_unknown"

var claudePctLegacyBelow = []uint64{2, 1, 336}

func pct1(n float64) float64 {
	return math.Round(n*10) / 10
}

func saturatingInt64(f float64) int64 {
	switch {
	case math.IsNaN(f):
		return 0
	case f >= math.MaxInt64:
		return math.MaxInt64
	case f <= math.MinInt64:
		return math.MinInt64
	}
	return int64(f)
}

func optional[T any](v T, ok bool) any {
	if !ok {
		return nil
	}
	return v
}

func ptrAny[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func ClaudePctIsLegacy(status map[string]any) bool {
	version, ok := status["version"].(string)
	if !ok {
		return true
	}
	parts, ok := rstime.ParseVersion(version)
	if !ok {
		return true
	}
	return slices.Compare(parts, claudePctLegacyBelow) < 0
}

func ttlSecsOf(v any) *int64 {
	switch t := v.(type) {
	case json.Number:
		n, err := t.Int64()
		if err != nil || n <= 0 {
			return nil
		}
		return &n
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return nil
		}
		unit, size := utf8.DecodeLastRuneInString(s)
		n, err := strconv.ParseInt(strings.TrimSpace(s[:len(s)-size]), 10, 64)
		if err != nil || n <= 0 {
			return nil
		}
		var mul int64
		switch unit {
		case 's':
			mul = 1
		case 'm':
			mul = 60
		case 'h':
			mul = 3600
		default:
			return nil
		}
		if n > math.MaxInt64/mul {
			return nil
		}
		secs := n * mul
		return &secs
	}
	return nil
}

func positiveI64(p *int64) *int64 {
	if p == nil || *p <= 0 {
		return nil
	}
	return p
}

func FromStatusline(statusJSON string) map[string]any {
	v, ok := decodeObject(statusJSON)
	if !ok {
		return nil
	}
	pc, ok := v["prompt_cache"].(map[string]any)
	if !ok {
		return nil
	}
	legacy := ClaudePctIsLegacy(v)
	ctx, _ := v["context_window"].(map[string]any)
	pct, hasPct := f64Of(ctx, "used_percentage")
	sizeRaw, hasSize := i64Of(ctx, "context_window_size")
	var size *int64
	if hasSize && sizeRaw > 0 {
		size = &sizeRaw
	}
	var usageSum *int64
	if cu, ok := ctx["current_usage"].(map[string]any); ok {
		var sum int64
		for _, k := range []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
			if n, ok := i64Of(cu, k); ok {
				sum += n
			}
		}
		usageSum = &sum
	}
	totalRaw, hasTotal := i64Of(ctx, "total_input_tokens")
	var total *int64
	if hasTotal && totalRaw > 0 {
		total = &totalRaw
	}
	var reversed *int64
	if legacy && hasPct && size != nil {
		r := saturatingInt64(math.Round(pct / 100.0 * float64(*size)))
		reversed = &r
	}
	var tokens *int64
	switch {
	case positiveI64(usageSum) != nil:
		tokens = usageSum
	case total != nil:
		tokens = total
	default:
		tokens = reversed
	}
	var contextPct *float64
	if tokens != nil && size != nil {
		p := pct1(float64(*tokens) / float64(*size) * 100)
		if p >= 0 && p <= 100 {
			contextPct = &p
		}
	}
	if contextPct == nil && legacy && hasPct {
		if p := pct1(pct); !math.IsInf(p, 0) {
			contextPct = &p
		}
	}
	var lastMiss any
	if s, ok := pc["last_miss_cause"].(string); ok {
		lastMiss = s
	}
	return map[string]any{
		"source":                 "statusline",
		"warm":                   optional(boolOf(pc, "warm")),
		"expires_at":             optional(i64Of(pc, "expires_at")),
		"ttl_secs":               ptrAny(ttlSecsOf(pc["ttl"])),
		"recache_tokens_if_cold": optional(i64Of(pc, "recache_tokens_if_cold")),
		"hit_ratio":              optional(f64Of(pc, "hit_ratio")),
		"last_miss_cause":        lastMiss,
		"caching_observed":       optional(boolOf(pc, "caching_observed")),
		"context_used_pct":       ptrAny(contextPct),
		"context_used_tokens":    ptrAny(tokens),
		"context_size":           ptrAny(size),
	}
}

func FromCodexUsage(u CodexUsage, ttlSecs *int64, nowMs int64) map[string]any {
	var expiresMs *int64
	if ttlSecs != nil {
		e := u.AtMs + *ttlSecs*1000
		expiresMs = &e
	}
	var expiresAt *int64
	if expiresMs != nil {
		x := *expiresMs / 1000
		expiresAt = &x
	}
	var hit *float64
	var used *int64
	if u.Input > 0 {
		used = &u.Input
		if !u.Compacted {
			h := math.Round(float64(u.Cached)/float64(u.Input)*1000) / 1000
			hit = &h
		}
	}
	var pct *float64
	var window *int64
	if u.Window > 0 {
		if used != nil {
			p := pct1(float64(u.Input) / float64(u.Window) * 100)
			pct = &p
		}
		w := u.Window
		window = &w
	}
	return map[string]any{
		"source":                 "rollout_estimate",
		"warm":                   used != nil && !u.Compacted && (expiresMs == nil || nowMs < *expiresMs),
		"expires_at":             ptrAny(expiresAt),
		"ttl_secs":               ptrAny(ttlSecs),
		"recache_tokens_if_cold": ptrAny(used),
		"hit_ratio":              ptrAny(hit),
		"last_miss_cause":        nil,
		"caching_observed":       u.Cached > 0,
		"context_used_pct":       ptrAny(pct),
		"context_used_tokens":    ptrAny(used),
		"context_size":           ptrAny(window),
	}
}

func MaskInvalidatedContext(raw string) (string, bool) {
	v, ok := decodeObject(raw)
	if !ok {
		return "", false
	}
	if _, ok := v["_agm_context_invalidated"]; !ok {
		return "", false
	}
	ctx, ok := v["context_window"].(map[string]any)
	if !ok {
		return "", false
	}
	positive := func(key string) bool {
		f, ok := f64Of(ctx, key)
		return ok && f > 0
	}
	var usageSum float64
	cu, hasUsage := ctx["current_usage"].(map[string]any)
	if hasUsage {
		for _, k := range []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
			if f, ok := f64Of(cu, k); ok {
				usageSum += f
			}
		}
	}
	if positive("used_percentage") || positive("total_input_tokens") || (hasUsage && usageSum > 0) {
		return "", false
	}
	ctx["used_percentage"] = nil
	ctx["total_input_tokens"] = nil
	delete(ctx, "current_usage")
	v[ContextUnknownKey] = true
	out, err := serdejson.MarshalString(v)
	return out, err == nil
}
