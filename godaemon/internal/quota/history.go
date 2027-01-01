package quota

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	poolFable    = "fable"
	poolFiveHour = "five_hour"
	poolSevenDay = "seven_day"
	poolGPTFive  = "claude_gpt_five_hour"
	poolGPTWeek  = "claude_gpt_seven_day"
)

type HistorySample struct {
	Key          string  `json:"key"`
	Pool         string  `json:"pool"`
	Plan         string  `json:"plan"`
	FiveUsed     float64 `json:"five_used"`
	FiveResetsAt string  `json:"five_resets_at"`
	WeekUsed     float64 `json:"week_used"`
	WeekResetsAt string  `json:"week_resets_at"`
	At           string  `json:"at"`
}

type HistorySegment struct {
	Key          string  `json:"key"`
	Pool         string  `json:"pool"`
	From         string  `json:"from"`
	To           string  `json:"to"`
	StartUsedPct float64 `json:"start_used_pct"`
	EndUsedPct   float64 `json:"end_used_pct"`
	DeltaUsedPct float64 `json:"delta_used_pct"`
	ResetsAt     string  `json:"resets_at"`
}

type History struct {
	Identity string           `json:"identity"`
	Since    string           `json:"since"`
	Until    string           `json:"until"`
	Keys     []string         `json:"keys"`
	Samples  []HistorySample  `json:"samples"`
	Segments []HistorySegment `json:"segments"`
}

type historyCache interface {
	HistoryKeys(ctx context.Context) ([]string, error)
	HistorySamples(ctx context.Context, keys []string, since, until time.Time) ([]HistorySample, error)
}

var defaultAccountKinds = map[string]string{"cc0": "claude", "co0": "codex", "gk0": "grok", "ag0": "agy"}

func historyKeyMatches(key, identity string) bool {
	if key == identity || strings.HasSuffix(key, "/"+identity) {
		return true
	}
	base := key[strings.LastIndexByte(key, '/')+1:]
	_, id, named := strings.Cut(base, ":")
	if named {
		return id == identity
	}
	kind, isDefault := defaultAccountKinds[identity]
	return isDefault && base == kind
}

func poolValue(pool string, s HistorySample) float64 {
	if pool == poolMain || pool == poolClaudeGPT || pool == poolSevenDay || pool == poolGPTWeek {
		return s.WeekUsed
	}
	return s.FiveUsed
}

func poolReset(pool string, s HistorySample) string {
	if pool == poolMain || pool == poolClaudeGPT || pool == poolSevenDay || pool == poolGPTWeek {
		return s.WeekResetsAt
	}
	return s.FiveResetsAt
}

func HistorySegments(samples []HistorySample) []HistorySegment {
	var out []HistorySegment
	for i, s := range samples {
		value := poolValue(s.Pool, s)
		reset := poolReset(s.Pool, s)
		if i == 0 || samples[i-1].Key != s.Key || samples[i-1].Pool != s.Pool {
			out = append(out, HistorySegment{Key: s.Key, Pool: s.Pool, From: s.At, To: s.At, StartUsedPct: value, EndUsedPct: value, ResetsAt: reset})
			continue
		}
		prev := &out[len(out)-1]
		if prev.ResetsAt != reset || value < prev.EndUsedPct {
			out = append(out, HistorySegment{Key: s.Key, Pool: s.Pool, From: s.At, To: s.At, StartUsedPct: value, EndUsedPct: value, ResetsAt: reset})
			continue
		}
		prev.To = s.At
		prev.EndUsedPct = value
	}
	for i := range out {
		out[i].DeltaUsedPct = out[i].EndUsedPct - out[i].StartUsedPct
	}
	return out
}

func (s *Store) History(ctx context.Context, identity string, since, until time.Time) (History, error) {
	out := History{Identity: identity, Since: since.UTC().Format(sampleLayout), Until: until.UTC().Format(sampleLayout), Keys: []string{}, Samples: []HistorySample{}, Segments: []HistorySegment{}}
	cache, ok := s.cache.(historyCache)
	if !ok {
		return out, nil
	}
	candidates, err := cache.HistoryKeys(ctx)
	if err != nil {
		return out, err
	}
	for _, key := range candidates {
		if historyKeyMatches(key, identity) {
			out.Keys = append(out.Keys, key)
		}
	}
	slices.Sort(out.Keys)
	if len(out.Keys) == 0 {
		return out, nil
	}
	samples, err := cache.HistorySamples(ctx, out.Keys, since, until)
	if err != nil {
		return out, err
	}
	out.Samples = samples
	out.Segments = HistorySegments(samples)
	if out.Segments == nil {
		out.Segments = []HistorySegment{}
	}
	return out, nil
}

func (c SQLCache) HistoryKeys(ctx context.Context) ([]string, error) {
	rows, err := c.DB.QueryContext(ctx, "SELECT DISTINCT key FROM quota_samples WHERE pool NOT LIKE ? ORDER BY key", coldPoolPrefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(db.StrictDests(&key)...); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

func (c SQLCache) HistorySamples(ctx context.Context, keys []string, since, until time.Time) ([]HistorySample, error) {
	if len(keys) == 0 {
		return []HistorySample{}, nil
	}
	placeholders := make([]string, len(keys))
	args := make([]any, 0, len(keys)+3)
	for i, key := range keys {
		placeholders[i] = "?"
		args = append(args, key)
	}
	args = append(args, since.UTC().Format(sampleLayout), until.UTC().Format(sampleLayout), coldPoolPrefix+"%")
	rows, err := c.DB.QueryContext(ctx, `SELECT key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at
		FROM quota_samples WHERE key IN (`+strings.Join(placeholders, ", ")+`) AND at >= ? AND at < ? AND pool NOT LIKE ? ORDER BY key, pool, at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HistorySample{}
	for rows.Next() {
		var s HistorySample
		if err := rows.Scan(db.StrictDests(&s.Key, &s.Pool, &s.Plan, &s.FiveUsed, &s.FiveResetsAt, &s.WeekUsed, &s.WeekResetsAt, &s.At)...); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (c SQLCache) SamplesSince(ctx context.Context, since time.Time) ([]HistorySample, error) {
	rows, err := c.DB.QueryContext(ctx, `SELECT key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at
		FROM quota_samples INDEXED BY idx_quota_samples_at WHERE at >= ? AND pool NOT LIKE ?`, since.UTC().Format(sampleLayout), coldPoolPrefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistorySample
	for rows.Next() {
		var s HistorySample
		if err := rows.Scan(db.StrictDests(&s.Key, &s.Pool, &s.Plan, &s.FiveUsed, &s.FiveResetsAt, &s.WeekUsed, &s.WeekResetsAt, &s.At)...); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
