package quota

import (
	"context"
	"database/sql"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	ColdKeep       = 14 * 24 * time.Hour
	coldLatest     = 20
	coldMinSamples = 3
	claudeMinCold  = 8
	coldPoolPrefix = "cold:"
	sevenDayCold   = "7d"
	coldWindowMark = "@"
)

type ColdSample struct {
	At       time.Time
	Model    string
	Plan     string
	Uncached int64
	Cached   int64
	Pct      float64
	ResetsAt time.Time
	Window   string
}

type ColdRate struct {
	PctPerToken float64
	Cached      int64
	Window      string
}

type coldKey struct{ key, model, plan, window string }

type coldRow struct {
	key    string
	sample ColdSample
}

type coldCache interface {
	SaveColdSample(ctx context.Context, key string, s ColdSample) error
	ColdSamples(ctx context.Context, since time.Time) ([]coldRow, error)
}

func (s *Store) AddColdSample(key string, sample ColdSample) {
	sample.At = sample.At.UTC().Truncate(time.Millisecond)
	if sample.Plan == "" {
		sample.Plan = s.planOf(key)
	}
	if !s.rememberCold(key, sample) {
		return
	}
	cache, ok := s.cache.(coldCache)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sampleWait)
	defer cancel()
	if err := cache.SaveColdSample(ctx, key, sample); err != nil {
		slog.Warn("cannot store a cold cache sample", "key", key, "model", sample.Model, "error", err)
	}
}

func (s *Store) rememberCold(key string, sample ColdSample) bool {
	if sample.Model == "" || sample.Uncached <= 0 || sample.Pct < 0 || sample.Pct == 0 && !claudeKey(key) || clock().Sub(sample.At) > ColdKeep {
		return false
	}
	id := coldKey{key, sample.Model, sample.Plan, sample.Window}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := slices.Clone(s.cold[id])
	at, found := slices.BinarySearchFunc(list, sample.At, func(x ColdSample, t time.Time) int { return x.At.Compare(t) })
	if found {
		list[at].Cached = max(list[at].Cached, sample.Cached)
		s.cold[id] = list
		return false
	}
	list = slices.Insert(list, at, sample)
	s.cold[id] = list[max(0, len(list)-coldLatest):]
	return true
}

func (s *Store) ColdRate(key, model string) (ColdRate, bool) {
	window := ""
	if s.NoFiveHour(key) {
		window = sevenDayCold
	}
	s.mu.Lock()
	samples, hasWindow := s.coldSamplesLocked(key, model, window)
	if hasWindow && len(samples) < coldMinSamples && !claudeKey(key) {
		samples = s.kindColdSamplesLocked(key, model, window)
	}
	s.mu.Unlock()
	pooled := claudeKey(key)
	need := coldMinSamples
	if pooled {
		need = claudeMinCold
	}
	if len(samples) < need {
		return ColdRate{}, false
	}
	var rates []float64
	var cached int64
	var pctSum, tokenSum float64
	for _, x := range samples {
		rates = append(rates, x.Pct/float64(x.Uncached))
		pctSum += x.Pct
		tokenSum += float64(x.Uncached)
		if x.Cached > 0 && x.Cached < x.Uncached {
			cached = x.Cached
		}
	}
	slices.Sort(rates)
	mid := len(rates) / 2
	median := rates[mid]
	if len(rates)%2 == 0 {
		median = (rates[mid-1] + rates[mid]) / 2
	}
	if pooled {
		median = pctSum / tokenSum
	}
	return ColdRate{PctPerToken: median, Cached: cached, Window: window}, true
}

func (s *Store) NeedsColdSamples(key, model string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	samples, hasWindow := s.coldSamplesLocked(key, model, "")
	return hasWindow && model != "" && len(samples) < coldMinSamples
}

func (s *Store) planOf(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q, ok := s.quotas[key]; ok && q.Plan != nil {
		return *q.Plan
	}
	return ""
}

func (s *Store) coldSamplesLocked(key, model, window string) ([]ColdSample, bool) {
	q, ok := s.quotas[key]
	if !ok || window == "" && q.FiveHour == nil || window == sevenDayCold && q.SevenDay == nil {
		return nil, false
	}
	plan := ""
	if q.Plan != nil {
		plan = *q.Plan
	}
	now := clock()
	var out []ColdSample
	for _, x := range s.cold[coldKey{key, model, plan, window}] {
		if now.Sub(x.At) <= ColdKeep {
			out = append(out, x)
		}
	}
	return out, true
}

func (s *Store) kindColdSamplesLocked(key, model, window string) []ColdSample {
	plan := ""
	if q, ok := s.quotas[key]; ok && q.Plan != nil {
		plan = *q.Plan
	}
	kind := kindOfKey(key)
	now := clock()
	var out []ColdSample
	for id, list := range s.cold {
		if id.model != model || id.plan != plan || id.window != window || kindOfKey(id.key) != kind {
			continue
		}
		for _, x := range list {
			if now.Sub(x.At) <= ColdKeep {
				out = append(out, x)
			}
		}
	}
	slices.SortFunc(out, func(a, b ColdSample) int { return a.At.Compare(b.At) })
	return out[max(0, len(out)-coldLatest):]
}

func kindOfKey(key string) string {
	if _, base, ok := strings.Cut(key, "/"); ok {
		key = base
	}
	kind, _, _ := strings.Cut(key, ":")
	return kind
}

func (s *Store) loadCold(ctx context.Context) {
	cache, ok := s.cache.(coldCache)
	if !ok {
		return
	}
	rows, err := cache.ColdSamples(ctx, clock().Add(-ColdKeep))
	if err != nil {
		slog.Warn("cannot load the cold cache samples", "error", err)
		return
	}
	for _, r := range rows {
		s.rememberCold(r.key, r.sample)
	}
}

func (c SQLCache) SaveColdSample(ctx context.Context, key string, s ColdSample) error {
	return db.WithWriteTx(ctx, c.DB, func(tx *sql.Tx) error {
		at := s.At.UTC().Format(sampleLayout)
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO quota_samples
         (key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			key, coldPool(s), s.Plan, s.Pct, s.ResetsAt.UTC().Format(sampleLayout), float64(s.Uncached), at, at)
		return err
	})
}

func (c SQLCache) ColdSamples(ctx context.Context, since time.Time) ([]coldRow, error) {
	rows, err := c.DB.QueryContext(ctx, `SELECT key, pool, plan, five_used, five_resets_at, week_used, at
         FROM quota_samples WHERE at >= ? AND pool LIKE ? ORDER BY at`, since.UTC().Format(sampleLayout), coldPoolPrefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []coldRow
	for rows.Next() {
		var r coldRow
		var pool, reset, at string
		var uncached float64
		if err := rows.Scan(db.StrictDests(&r.key, &pool, &r.sample.Plan, &r.sample.Pct, &reset, &uncached, &at)...); err != nil {
			return nil, err
		}
		r.sample.Model, r.sample.Window, _ = strings.Cut(strings.TrimPrefix(pool, coldPoolPrefix), coldWindowMark)
		r.sample.Uncached = int64(uncached)
		if r.sample.ResetsAt, err = time.Parse(sampleLayout, reset); err != nil {
			return nil, err
		}
		if r.sample.At, err = time.Parse(sampleLayout, at); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func coldPool(s ColdSample) string {
	if s.Window == "" {
		return coldPoolPrefix + s.Model
	}
	return coldPoolPrefix + s.Model + coldWindowMark + s.Window
}

func claudeKey(key string) bool {
	_, ok := ClaudeIdentityOfKey(key)
	return ok
}
