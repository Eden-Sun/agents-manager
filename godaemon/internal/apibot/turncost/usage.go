package turncost

import "context"

const sqlTotals = `SELECT COUNT(*),
                COALESCE(SUM(state='recorded'),0), COALESCE(SUM(state='reserved'),0), COALESCE(SUM(state='unknown'),0), COALESCE(SUM(state='failed'),0),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(estimated_microusd,0) END),0),
                COALESCE(SUM(CASE WHEN state='reserved' THEN reserved_microusd END),0),
                COALESCE(SUM(CASE WHEN state='unknown' THEN COALESCE(estimated_microusd,reserved_microusd) END),0),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.input_tokens'),0) - COALESCE(json_extract(usage_json,'$.cached_tokens'),0) - COALESCE(json_extract(usage_json,'$.cache_write_tokens'),0) END),0),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.cache_read_input_tokens'),json_extract(usage_json,'$.cached_tokens'),0) END),0),
                COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(json_extract(usage_json,'$.cache_creation_input_tokens'),json_extract(usage_json,'$.cache_write_tokens'),0) END),0)
         FROM api_bot_attempts WHERE bot_id=?`

const (
	sqlOutput    = `SELECT COALESCE(SUM(COALESCE(json_extract(usage_json,'$.output_tokens'),0)),0) FROM api_bot_attempts WHERE bot_id=? AND state='recorded'`
	sqlLast      = `SELECT actual_speed, requested_speed, usage_json, created_at FROM api_bot_attempts WHERE bot_id=? AND state='recorded' ORDER BY created_at DESC, ordinal DESC LIMIT 1`
	sqlLastUsage = `SELECT usage_json FROM api_bot_attempts WHERE bot_id=? AND state='recorded' ORDER BY created_at DESC, ordinal DESC LIMIT 1`
)

type Totals struct {
	Total, Recorded, Reserved, Unknown, Failed   int64
	RecordedMicro, ReservedMicro, UnknownMicro   int64
	Input, CacheRead, CacheCreation, OutputTotal int64
}

func UsageTotals(ctx context.Context, q Queryer, botID string) (Totals, error) {
	t, err := queryOne(ctx, q, sqlTotals, []any{botID}, func(r *row) Totals {
		return Totals{
			Total: r.i64(), Recorded: r.i64(), Reserved: r.i64(), Unknown: r.i64(), Failed: r.i64(),
			RecordedMicro: r.i64(), ReservedMicro: r.i64(), UnknownMicro: r.i64(),
			Input: r.i64(), CacheRead: r.i64(), CacheCreation: r.i64(),
		}
	})
	if err != nil {
		return Totals{}, err
	}
	t.OutputTotal, err = queryOne(ctx, q, sqlOutput, []any{botID}, (*row).i64)
	return t, err
}

func (t Totals) HitRate() any {
	denom := t.Input + t.CacheRead + t.CacheCreation
	if denom <= 0 {
		return nil
	}
	return float64(t.CacheRead) / float64(denom)
}

func LastRequest(ctx context.Context, q Queryer, botID string) (any, error) {
	last, err := queryOptional(ctx, q, sqlLast, []any{botID}, func(r *row) map[string]any {
		actual, requested, usage, at := r.optStr(), r.str(), r.optStr(), r.str()
		return lastJSON(actual, requested, usage, at)
	})
	if err != nil || last == nil {
		return nil, err
	}
	return *last, nil
}

func lastJSON(actual *string, requested string, usage *string, at string) map[string]any {
	parsed, _ := parseUsage(usage)
	u, _ := parsed.(map[string]any)
	speed := requested
	if actual != nil {
		speed = *actual
	}
	var effort any
	if s, ok := u["effort"].(string); ok {
		effort = s
	}
	lowered, _ := u["auto_lowered_effort"].(bool)
	cached, cacheWrite := asI64(u["cached_tokens"]), asI64(u["cache_write_tokens"])
	return map[string]any{
		"speed": speed, "at": at,
		"input_tokens":                asI64(u["input_tokens"]) - cached - cacheWrite,
		"output_tokens":               asI64(u["output_tokens"]),
		"cache_read_input_tokens":     max(asI64(u["cache_read_input_tokens"]), cached),
		"cache_creation_input_tokens": max(asI64(u["cache_creation_input_tokens"]), cacheWrite),
		"effort":                      effort,
		"auto_lowered_effort":         lowered,
	}
}

func LastContextTokens(ctx context.Context, q Queryer, botID string) (any, error) {
	raw, err := queryOptional(ctx, q, sqlLastUsage, []any{botID}, (*row).optStr)
	if err != nil || raw == nil {
		return nil, err
	}
	usage, ok := parseUsage(*raw)
	if !ok {
		return nil, nil
	}
	return ContextTokens(usage), nil
}
