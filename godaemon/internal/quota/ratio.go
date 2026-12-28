package quota

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaratio"
)

const (
	RatioEvery      = 10 * time.Minute
	SampleKeep      = 30 * 24 * time.Hour
	sampleMinGap    = 5 * time.Minute
	sampleHeartbeat = 30 * time.Minute
	lastSamples     = 4
	sampleWait      = 5 * time.Second
	sampleLayout    = "2006-01-02T15:04:05.000Z"

	poolMain      = "main"
	poolClaudeGPT = "claude_gpt"
)

type sampleKey struct{ key, pool string }

type WeekRatio struct {
	Value float64 `json:"value"`
	Low   float64 `json:"low"`
	High  float64 `json:"high"`
	At    string  `json:"at"`
}

type sampleCache interface {
	SaveSample(ctx context.Context, key, pool string, s quotaratio.Sample) error
	Samples(ctx context.Context, since time.Time) (map[sampleKey][]quotaratio.Sample, error)
	PruneSamples(ctx context.Context, before time.Time) error
}

type windowPair struct {
	pool, field string
	five, week  *Window
}

func windowPairs(q *Quota) []windowPair {
	return []windowPair{
		{poolMain, "week_ratio", q.FiveHour, q.SevenDay},
		{poolClaudeGPT, "claude_gpt_week_ratio", q.ClaudeGPTFiveHour, q.ClaudeGPTWeekly},
	}
}

func sampleOf(p windowPair, plan *string) (quotaratio.Sample, bool) {
	if p.five == nil || p.week == nil || p.five.ObservedAt == nil || p.week.ObservedAt == nil {
		return quotaratio.Sample{}, false
	}
	at, okAt := ParseUTC(*p.five.ObservedAt)
	weekAt, okWeekAt := ParseUTC(*p.week.ObservedAt)
	fiveReset, okFive := optTime(p.five.ResetsAt)
	weekReset, okWeek := optTime(p.week.ResetsAt)
	if !okAt || !okWeekAt || !okFive || !okWeek || !at.Equal(weekAt) {
		return quotaratio.Sample{}, false
	}
	s := quotaratio.Sample{Five: p.five.UsedPct, FiveReset: fiveReset, Week: p.week.UsedPct, WeekReset: weekReset, At: at}
	if plan != nil {
		s.Plan = *plan
	}
	return s, true
}

func singleSample(w *Window, plan *string, freshAt string, week bool) (quotaratio.Sample, bool) {
	if w == nil || w.ObservedAt == nil || *w.ObservedAt != freshAt {
		return quotaratio.Sample{}, false
	}
	at, ok := ParseUTC(*w.ObservedAt)
	if !ok {
		return quotaratio.Sample{}, false
	}
	reset := at
	if w.ResetsAt != nil {
		if t, ok := optTime(w.ResetsAt); ok {
			reset = t
		}
	}
	sample := quotaratio.Sample{FiveReset: reset, WeekReset: reset, At: at}
	if plan != nil {
		sample.Plan = *plan
	}
	if week {
		sample.Week = w.UsedPct
	} else {
		sample.Five = w.UsedPct
	}
	return sample, true
}

type sampleCandidate struct {
	id     sampleKey
	sample quotaratio.Sample
}

func sampleCandidates(q *Quota) []sampleCandidate {
	var out []sampleCandidate
	for _, p := range windowPairs(q) {
		if sample, ok := sampleOf(p, q.Plan); ok {
			out = append(out, sampleCandidate{sampleKey{pool: p.pool}, sample})
			continue
		}
		fivePool, weekPool := poolFiveHour, poolSevenDay
		if p.pool == poolClaudeGPT {
			fivePool, weekPool = poolGPTFive, poolGPTWeek
		}
		if sample, ok := singleSample(p.five, q.Plan, q.UpdatedAt, false); ok {
			out = append(out, sampleCandidate{sampleKey{pool: fivePool}, sample})
		}
		if sample, ok := singleSample(p.week, q.Plan, q.UpdatedAt, true); ok {
			out = append(out, sampleCandidate{sampleKey{pool: weekPool}, sample})
		}
	}
	if sample, ok := singleSample(q.Fable, q.Plan, q.UpdatedAt, false); ok {
		out = append(out, sampleCandidate{sampleKey{pool: poolFable}, sample})
	}
	return out
}

func (s *Store) saveSamples(key string, q Quota) {
	cache, ok := s.cache.(sampleCache)
	if !ok {
		return
	}
	for _, c := range sampleCandidates(&q) {
		id := c.id
		id.key = key
		sample := c.sample
		s.mu.Lock()
		last := s.sampled[id]
		s.mu.Unlock()
		if id.pool == poolMain || id.pool == poolClaudeGPT {
			if slices.ContainsFunc(last, sample.Repeats) {
				continue
			}
		} else if len(last) > 0 {
			prev := last[len(last)-1]
			if sample.At.Sub(prev.At) < sampleMinGap {
				continue
			}
			if sample.Repeats(prev) && sample.At.Sub(prev.At) < sampleHeartbeat {
				continue
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), sampleWait)
		err := cache.SaveSample(ctx, key, id.pool, sample)
		cancel()
		if err != nil {
			slog.Warn("cannot store a quota sample", "key", key, "pool", id.pool, "error", err)
			continue
		}
		s.mu.Lock()
		s.sampled[id] = append(slices.Clone(last[max(0, len(last)-lastSamples+1):]), sample)
		s.mu.Unlock()
	}
}

func (s *Store) valueWithRatio(key string, q Quota, stale bool) (map[string]any, error) {
	value, err := QuotaValue(q, stale)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range windowPairs(&q) {
		if r, ok := s.ratios[sampleKey{key, p.pool}]; ok && p.five != nil && p.week != nil {
			value[p.field] = r
		}
	}
	return value, nil
}

func (s *Store) RefreshRatios(ctx context.Context) error {
	cache, ok := s.cache.(sampleCache)
	if !ok {
		return nil
	}
	now := clock()
	if err := cache.PruneSamples(ctx, now.Add(-SampleKeep)); err != nil {
		slog.Warn("cannot drop old quota samples", "error", err)
	}
	samples, err := cache.Samples(ctx, now.Add(-quotaratio.Keep))
	if err != nil {
		return err
	}
	next := map[sampleKey]WeekRatio{}
	for id, list := range samples {
		if r, ok := quotaratio.Estimate(list, now); ok {
			r = r.Rounded()
			next[id] = WeekRatio{Value: r.Value, Low: r.Low, High: r.High, At: now.UTC().Format(sampleLayout)}
		}
	}
	changed := map[string]bool{}
	s.mu.Lock()
	for id, r := range next {
		old, had := s.ratios[id]
		if had && old.Value == r.Value && old.Low == r.Low && old.High == r.High {
			next[id] = old
			continue
		}
		changed[id.key] = true
	}
	for id := range s.ratios {
		if _, still := next[id]; !still {
			changed[id.key] = true
		}
	}
	s.ratios = next
	s.mu.Unlock()
	keys := make([]string, 0, len(changed))
	for key := range changed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		release := s.writes.Lock(key)
		s.mu.Lock()
		q, ok := s.quotas[key]
		q = q.Clone()
		_, flagged := s.stale[key]
		s.mu.Unlock()
		release()
		if ok {
			s.emitQuota(q.Host, key, q, ReadingIsStale(&q, flagged, now))
		}
	}
	return nil
}

func (c SQLCache) SaveSample(ctx context.Context, key, pool string, s quotaratio.Sample) error {
	return db.WithWriteTx(ctx, c.DB, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO quota_samples
         (key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			key, pool, s.Plan, s.Five, s.FiveReset.UTC().Format(sampleLayout), s.Week, s.WeekReset.UTC().Format(sampleLayout), s.At.UTC().Format(sampleLayout))
		return err
	})
}

func (c SQLCache) Samples(ctx context.Context, since time.Time) (map[sampleKey][]quotaratio.Sample, error) {
	rows, err := c.DB.QueryContext(ctx, `SELECT key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at
         FROM quota_samples WHERE at >= ? AND pool IN (?, ?) ORDER BY at`, since.UTC().Format(sampleLayout), poolMain, poolClaudeGPT)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[sampleKey][]quotaratio.Sample{}
	for rows.Next() {
		var id sampleKey
		var s quotaratio.Sample
		var fiveReset, weekReset, at string
		if err := rows.Scan(db.StrictDests(&id.key, &id.pool, &s.Plan, &s.Five, &fiveReset, &s.Week, &weekReset, &at)...); err != nil {
			return nil, err
		}
		for _, f := range []struct {
			raw string
			to  *time.Time
		}{{fiveReset, &s.FiveReset}, {weekReset, &s.WeekReset}, {at, &s.At}} {
			if *f.to, err = time.Parse(sampleLayout, f.raw); err != nil {
				return nil, err
			}
		}
		out[id] = append(out[id], s)
	}
	return out, rows.Err()
}

func (c SQLCache) PruneSamples(ctx context.Context, before time.Time) error {
	return db.WithWriteTx(ctx, c.DB, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM quota_samples WHERE at < ?", before.UTC().Format(sampleLayout))
		return err
	})
}
