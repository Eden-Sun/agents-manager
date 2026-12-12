package turncost

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const sqlRecentTurns = `SELECT turn_id, COUNT(*),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(estimated_microusd,0) END),0),
                COALESCE(SUM(CASE WHEN state='reserved' THEN reserved_microusd END),0),
                COALESCE(SUM(state='reserved'),0),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.input_tokens'),0) - COALESCE(json_extract(usage_json,'$.cached_tokens'),0) - COALESCE(json_extract(usage_json,'$.cache_write_tokens'),0) END),0),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.output_tokens'),0) END),0),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.cache_read_input_tokens'),json_extract(usage_json,'$.cached_tokens'),0) END),0),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.cache_creation_input_tokens'),json_extract(usage_json,'$.cache_write_tokens'),0) END),0),
                MAX(requested_speed), MIN(created_at),
                MAX(json_extract(usage_json,'$.effort')),
                MAX(json_extract(usage_json,'$.auto_lowered_effort')),
                SUM(CASE WHEN state='recorded' THEN json_extract(usage_json,'$.reasoning_tokens') END)
         FROM api_bot_attempts WHERE bot_id=? AND turn_id IS NOT NULL AND turn_id<>''
         GROUP BY turn_id ORDER BY MAX(created_at) DESC, MAX(ordinal) DESC LIMIT 50`

const (
	sqlCacheLast    = `SELECT a.finished_at, t.cache_ttl_secs FROM api_bot_attempts a LEFT JOIN turns t ON t.id=a.turn_id WHERE a.bot_id=? AND a.state='recorded' AND a.finished_at IS NOT NULL ORDER BY a.finished_at DESC, a.ordinal DESC LIMIT 1`
	sqlCacheWorking = `SELECT EXISTS(SELECT 1 FROM api_bot_attempts WHERE bot_id=? AND state='reserved')`
	sqlBotKind      = `SELECT kind FROM bots WHERE id=?`
)

func optional[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func RecentTurns(ctx context.Context, q Queryer, botID string) ([]map[string]any, error) {
	return queryAll(ctx, q, sqlRecentTurns, []any{botID}, func(r *row) map[string]any {
		turn := map[string]any{
			"turn_id":            r.str(),
			"requests":           r.i64(),
			"cost_usd":           float64(r.i64()) / 1e6,
			"reserved_usd":       float64(r.i64()) / 1e6,
			"in_flight":          r.i64() > 0,
			"input_tokens":       r.i64(),
			"output_tokens":      r.i64(),
			"cache_read_tokens":  r.i64(),
			"cache_write_tokens": r.i64(),
			"speed":              optional(r.optStr()),
			"started_at":         optional(r.optStr()),
			"effort":             optional(r.optStr()),
		}
		lowered := r.optI64()
		turn["auto_lowered_effort"] = lowered != nil && *lowered != 0
		if reasoning := r.optI64(); reasoning != nil {
			turn["reasoning_tokens"] = *reasoning
		}
		return turn
	})
}

func asI64(v any) int64 {
	n, ok := v.(json.Number)
	if !ok {
		return 0
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil {
		return 0
	}
	return i
}

func parseUsage(raw *string) (any, bool) {
	if raw == nil {
		return nil, false
	}
	v, err := serdejson.DecodeAny(*raw)
	return v, err == nil
}

func ContextTokens(usage any) int64 {
	src, _ := usage.(map[string]any)
	if iterations, ok := src["iterations"].([]any); ok && len(iterations) > 0 {
		if last, ok := iterations[len(iterations)-1].(map[string]any); ok {
			src = last
		}
	}
	return asI64(src["input_tokens"]) + asI64(src["cache_read_input_tokens"]) + asI64(src["cache_creation_input_tokens"])
}

type lastRequest struct {
	at  string
	ttl *int64
}

func CacheInfo(ctx context.Context, q Queryer, botID string) (map[string]any, error) {
	last, err := queryOptional(ctx, q, sqlCacheLast, []any{botID}, func(r *row) lastRequest {
		return lastRequest{at: r.str(), ttl: r.optI64()}
	})
	if err != nil {
		return nil, err
	}
	working, err := queryOne(ctx, q, sqlCacheWorking, []any{botID}, (*row).boolean)
	if err != nil {
		return nil, err
	}
	kind, err := queryOptional(ctx, q, sqlBotKind, []any{botID}, (*row).str)
	if err != nil {
		return nil, err
	}
	if kind != nil && *kind != kinds.ClaudeAPI {
		var at any
		if last != nil {
			at = last.at
		}
		return map[string]any{"last_request_at": at, "ttl_secs": nil, "expires_at": nil, "working": working}, nil
	}
	return cacheJSON(last, working), nil
}

func cacheJSON(last *lastRequest, working bool) map[string]any {
	if last == nil {
		return map[string]any{"last_request_at": nil, "ttl_secs": nil, "expires_at": nil, "working": working}
	}
	ttl, ok := cacheclock.TTLSecsFor(kinds.ClaudeAPI, last.ttl)
	if !ok {
		ttl = cacheclock.APITTLDefaultSecs
	}
	var expires any
	if at, ok := rstime.ParseRFC3339(last.at); ok {
		expires = at.Add(time.Duration(ttl) * time.Second).ISOMillis()
	}
	return map[string]any{"last_request_at": last.at, "ttl_secs": ttl, "expires_at": expires, "working": working}
}
