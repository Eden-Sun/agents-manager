package forecastsvc

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var base = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

const stamp = "2006-01-02T15:04:05.000Z"

func at(d time.Duration) string { return base.Add(d).Format(stamp) }

func win(used float64, reset string) *quota.Window {
	w := &quota.Window{UsedPct: used}
	if reset != "" {
		w.ResetsAt = &reset
	}
	return w
}

type fake struct {
	readings map[string]quota.Quota
	rows     []quota.HistorySample
	err      error
	now      time.Time
	queries  int
}

func (f *fake) service() *Service {
	return &Service{
		Readings: func() (map[string]quota.Quota, map[string]bool) { return f.readings, nil },
		Samples: func(_ context.Context, since time.Time) ([]quota.HistorySample, error) {
			f.queries++
			var out []quota.HistorySample
			for _, r := range f.rows {
				if t, _ := quota.ParseUTC(r.At); !t.Before(since) {
					out = append(out, r)
				}
			}
			return out, f.err
		},
		Now:  func() time.Time { return f.now },
		Wait: time.Minute,
	}
}

func snapshot(t *testing.T, s *Service, readings map[string]quota.Quota) map[string]any {
	t.Helper()
	kinds := map[string]any{}
	for k, q := range readings {
		v, err := quota.QuotaValue(q, false)
		if err != nil {
			t.Fatal(err)
		}
		kinds[k] = v
	}
	snap := map[string]any{"kinds": kinds}
	s.Annotate(context.Background(), snap)
	if _, err := json.Marshal(snap); err != nil {
		t.Fatalf("snapshot is not JSON: %v", err)
	}
	return snap
}

func window(snap map[string]any, key, name string) *View {
	cell := snap["kinds"].(map[string]any)[key].(map[string]any)
	w, _ := cell[name].(map[string]any)
	if v, ok := w["forecast"].(View); ok {
		return &v
	}
	return nil
}

func pool(snap map[string]any, key, name string) PoolSummary {
	cell := snap["kinds"].(map[string]any)[key].(map[string]any)
	pools, _ := cell["forecast"].(map[string]PoolSummary)
	return pools[name]
}

func run(t *testing.T, f *fake) map[string]any {
	t.Helper()
	return snapshot(t, f.service(), f.readings)
}

func reading(five, seven *quota.Window) quota.Quota {
	return quota.Quota{FiveHour: five, SevenDay: seven, UpdatedAt: at(0), Host: "local", Source: "statusline"}
}

func row(key, pool string, d time.Duration, used float64, reset time.Duration) quota.HistorySample {
	return quota.HistorySample{Key: key, Pool: pool, At: at(d), FiveUsed: used, WeekUsed: used, FiveResetsAt: at(reset), WeekResetsAt: at(reset)}
}

func TestFirstHoursUnstartedStaleAndNoData(t *testing.T) {
	stale := reading(win(10, at(time.Hour)), nil)
	stale.UpdatedAt = at(-3 * time.Hour)
	f := &fake{now: base, readings: map[string]quota.Quota{
		"claude":     reading(win(2, at(4*time.Hour+50*time.Minute)), nil),
		"codex":      reading(win(0, ""), nil),
		"grok":       stale,
		"claude:bad": {FiveHour: win(5, at(time.Hour)), UpdatedAt: "nonsense"},
	}}
	snap := run(t, f)
	if v := window(snap, "claude", winFive); v == nil || v.NeedPct == nil {
		t.Fatalf("first minutes after a reset = %+v", v)
	}
	if v := window(snap, "codex", winFive); v.Verdict != "ample" || v.Reason != "unstarted" || v.NeedPct != nil || v.Cover != nil {
		t.Fatalf("unstarted = %+v", v)
	}
	if v := window(snap, "grok", winFive); v.Verdict != "unknown" || v.Reason != "stale" || *v.ReadingAge != 3*3600 {
		t.Fatalf("stale = %+v", v)
	}
	if v := window(snap, "claude:bad", winFive); v.Verdict != "unknown" || v.Reason != "no_samples" || v.LeftPct != nil || v.ReadingAge != nil {
		t.Fatalf("no samples = %+v", v)
	}
}

func TestHostCopiesMergeOnlyByAccountAndLiveWins(t *testing.T) {
	account := "same"
	mine := reading(win(60, at(2*time.Hour)), nil)
	mine.Account = &account
	other := mine
	other.Host = "m4p"
	other.UpdatedAt = at(-2 * time.Hour)
	other.FiveHour = win(30, at(2*time.Hour))
	f := &fake{now: base, readings: map[string]quota.Quota{"claude": mine, "m4p/claude": other},
		rows: []quota.HistorySample{row("claude", "five_hour", 0, 5, 2*time.Hour)}}
	snap := run(t, f)
	for _, key := range []string{"claude", "m4p/claude"} {
		if v := window(snap, key, winFive); v.LeftPct == nil || *v.LeftPct != 40 {
			t.Fatalf("%s merged = %+v, want the newest live reading", key, v)
		}
	}
	mine.Account, other.Account = nil, nil
	f.readings = map[string]quota.Quota{"claude": mine, "m4p/claude": other}
	if v := window(run(t, f), "m4p/claude", winFive); v.Verdict != "unknown" {
		t.Fatalf("copies without an account id were merged: %+v", v)
	}
}

func TestLimitHitAndWorstWindowOfAPool(t *testing.T) {
	bucket := "five_hour"
	hit := reading(nil, win(1, at(6*24*time.Hour)))
	hit.LimitHit = &quota.LimitHit{At: at(-time.Minute), Bucket: &bucket}
	f := &fake{now: base, readings: map[string]quota.Quota{
		"codex":  hit,
		"claude": reading(win(99, at(time.Hour)), win(1, at(6*24*time.Hour))),
		"grok":   reading(win(1, ""), win(1, at(3*24*time.Hour))),
	}}
	snap := run(t, f)
	if p := pool(snap, "codex", "main"); !p.LimitHit || p.Window != winFive {
		t.Fatalf("hit on a window without a reading = %+v", p)
	}
	if p := pool(snap, "claude", "main"); p.Verdict != "short" || p.Window != winFive {
		t.Fatalf("worst of = %+v", p)
	}
	if p := pool(snap, "grok", "main"); p.Verdict != "unknown" {
		t.Fatalf("unknown next to ample = %+v", p)
	}
}

func TestEqualVerdictsNameTheTighterWindow(t *testing.T) {
	f := &fake{now: base, readings: map[string]quota.Quota{"claude": reading(win(10, at(2*time.Hour)), win(92, at(3*time.Hour)))}}
	if p := pool(run(t, f), "claude", "main"); p.Verdict != "ample" || p.Window != winSeven {
		t.Fatalf("limiting window = %+v", p)
	}
}

func TestAFailedHistoryReadIsNeverAmple(t *testing.T) {
	f := &fake{now: base, err: errors.New("locked"), readings: map[string]quota.Quota{"codex": reading(win(0, ""), nil)}}
	s := f.service()
	if v := window(snapshot(t, s, f.readings), "codex", winFive); v.Verdict != "unknown" || v.Reason != reasonHistory {
		t.Fatalf("view = %+v", v)
	}
	f.err = nil
	if v := window(snapshot(t, s, f.readings), "codex", winFive); v.Verdict != "ample" {
		t.Fatalf("the failure was cached: %+v", v)
	}
}

func TestResultIsCachedUntilANewReadingOrAMinute(t *testing.T) {
	f := &fake{now: base, readings: map[string]quota.Quota{"claude": reading(win(10, at(2*time.Hour)), nil)}}
	s := f.service()
	snapshot(t, s, f.readings)
	f.now = base.Add(30 * time.Second)
	if v := window(snapshot(t, s, f.readings), "claude", winFive); f.queries != 1 || *v.ReadingAge != 30 {
		t.Fatalf("queries = %d, view = %+v", f.queries, v)
	}
	f.readings = map[string]quota.Quota{"claude": reading(win(11, at(2*time.Hour)), nil)}
	if v := window(snapshot(t, s, f.readings), "claude", winFive); f.queries != 2 || *v.LeftPct != 89 {
		t.Fatalf("queries = %d, view = %+v", f.queries, v)
	}
	f.now = base.Add(2 * time.Minute)
	snapshot(t, s, f.readings)
	if f.queries != 3 {
		t.Fatalf("queries = %d after the cache expired", f.queries)
	}
}

func TestASlowHistoryReadDoesNotHoldTheRoute(t *testing.T) {
	release := make(chan struct{})
	f := &fake{now: base, readings: map[string]quota.Quota{"codex": reading(win(0, ""), nil)}}
	s := f.service()
	read := s.Samples
	s.Samples = func(ctx context.Context, since time.Time) ([]quota.HistorySample, error) {
		<-release
		return read(ctx, since)
	}
	s.Wait = time.Millisecond
	if v := window(snapshot(t, s, f.readings), "codex", winFive); v.Verdict != "unknown" || v.Reason != reasonLoading {
		t.Fatalf("while loading = %+v", v)
	}
	s.Wait = time.Minute
	close(release)
	if v := window(snapshot(t, s, f.readings), "codex", winFive); v.Verdict != "ample" {
		t.Fatalf("after loading = %+v", v)
	}
}

func TestThirtyDaysOfSamplesStayCheap(t *testing.T) {
	dir, conn := testdb.Fresh(t, "")
	rw, err := db.OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	cache := quota.SQLCache{DB: conn}
	keys := []string{"claude", "claude:a", "claude:b", "codex", "codex:a", "agy", "agy:a", "grok"}
	tx, err := rw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	insert, err := tx.Prepare(`INSERT INTO quota_samples (key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at) VALUES (?, ?, '', ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	const step = 10 * time.Minute
	rows := 0
	for _, key := range keys {
		for _, p := range []string{"main", "fable"} {
			for d := -30 * 24 * time.Hour; d < 0; d += step {
				when := base.Add(d)
				five := when.Truncate(5 * time.Hour).Add(5 * time.Hour)
				week := when.Truncate(7 * 24 * time.Hour).Add(7 * 24 * time.Hour)
				used := 80 * when.Sub(five.Add(-5*time.Hour)).Hours() / 5
				if _, err := insert.Exec(key, p, used, five.Format(stamp), used, week.Format(stamp), when.Format(stamp)); err != nil {
					t.Fatal(err)
				}
				rows++
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	readings := map[string]quota.Quota{}
	for _, key := range keys {
		q := reading(win(20, at(2*time.Hour)), win(20, at(3*24*time.Hour)))
		q.Fable = win(20, at(3*24*time.Hour))
		readings[key] = q
	}
	now := base
	s := &Service{Readings: func() (map[string]quota.Quota, map[string]bool) { return readings, nil }, Samples: cache.SamplesSince, Now: func() time.Time { return now }, Wait: time.Minute}
	timed := func() time.Duration {
		start := time.Now()
		snapshot(t, s, readings)
		return time.Since(start)
	}
	cold := timed()
	warm := timed()
	now = base.Add(2 * time.Minute)
	recompute := timed()
	t.Logf("rows=%d first=%s cached=%s recompute=%s", rows, cold, warm, recompute)
	if warm > time.Second {
		t.Fatalf("cached read took %s", warm)
	}
}
