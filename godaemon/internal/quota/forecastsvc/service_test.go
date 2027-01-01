package forecastsvc

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota/forecast"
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
	stale    map[string]bool
	err      error
	now      time.Time
	queries  int
}

func (f *fake) service() *Service {
	return &Service{
		Readings: func() (map[string]quota.Quota, map[string]bool) { return f.readings, f.stale },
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

const (
	h   = time.Hour
	day = 24 * time.Hour
)

func hist(key, pool string, used float64, reset time.Duration) []quota.HistorySample {
	return []quota.HistorySample{row(key, pool, -2*h, used, reset), row(key, pool, -h-time.Minute, used, reset)}
}

func rows(parts ...[]quota.HistorySample) []quota.HistorySample { return slices.Concat(parts...) }

func want(t *testing.T, v *View, verdict, reason string) {
	t.Helper()
	if v == nil || string(v.Verdict) != verdict || v.Reason != reason {
		t.Fatalf("view = %+v, want %s %q", v, verdict, reason)
	}
}

func one(key string, q quota.Quota, stored ...[]quota.HistorySample) *fake {
	return &fake{now: base, readings: map[string]quota.Quota{key: q}, rows: rows(stored...)}
}

func TestTooLittleHistoryIsUnknown(t *testing.T) {
	q := reading(win(20, at(2*h)), nil)
	q.ArgonWeekly = win(20, at(3*day))
	f := one("claude", q, []quota.HistorySample{row("claude", "five_hour", -59*time.Minute, 20, 2*h)})
	snap := run(t, f)
	want(t, window(snap, "claude", winFive), "unknown", reasonShort)
	want(t, window(snap, "claude", winArgon), "unknown", reasonShort)
	if v := window(snap, "claude", winFive); v.NeedPct != nil || v.Cover != nil {
		t.Fatalf("an unknown verdict kept its projection: %+v", v)
	}
	f.rows = []quota.HistorySample{row("claude", "five_hour", -time.Hour, 20, 2*h)}
	want(t, window(run(t, f), "claude", winFive), "ample", "")
}

func TestShortAndUnstartedSurviveWithoutHistory(t *testing.T) {
	bucket := "five_hour"
	full := reading(win(99, at(h)), nil)
	hit := reading(win(10, at(h)), nil)
	hit.LimitHit = &quota.LimitHit{At: at(-time.Minute), Bucket: &bucket}
	old := reading(win(0, ""), nil)
	old.UpdatedAt = at(-3 * h)
	f := &fake{now: base, readings: map[string]quota.Quota{"claude": full, "codex": hit, "grok": reading(win(0, ""), nil), "agy": old}}
	snap := run(t, f)
	want(t, window(snap, "claude", winFive), "short", "remaining_under_2")
	want(t, window(snap, "codex", winFive), "short", reasonLimit)
	want(t, window(snap, "grok", winFive), "ample", "unstarted")
	want(t, window(snap, "agy", winFive), "unknown", reasonStale)
}

func TestTheStaleFlagAndAStaleReadingAreNeverAmple(t *testing.T) {
	f := one("codex", reading(win(0, ""), win(1, at(3*day))), hist("codex", "seven_day", 1, 3*day))
	f.stale = map[string]bool{"codex": true}
	snap := run(t, f)
	want(t, window(snap, "codex", winFive), "unknown", reasonStale)
	want(t, window(snap, "codex", winSeven), "unknown", reasonStale)
	f.stale = nil
	q := f.readings["codex"]
	q.UpdatedAt = at(-40 * time.Minute)
	f.readings["codex"] = q
	want(t, window(run(t, f), "codex", winFive), "unknown", reasonStale)
}

func TestHostCopiesAreNeverMergedAndLiveWins(t *testing.T) {
	account := "same"
	mine := reading(win(95, at(2*h)), nil)
	mine.Account = &account
	other := reading(win(5, at(2*h)), nil)
	other.Account = &account
	other.Host = "m4p"
	bucket := "five_hour"
	other.LimitHit = &quota.LimitHit{At: at(-time.Minute), Bucket: &bucket}
	f := &fake{now: base, readings: map[string]quota.Quota{"claude": mine, "m4p/claude": other},
		rows: rows(hist("claude", "five_hour", 95, 2*h), []quota.HistorySample{row("claude", "five_hour", 0, 5, 2*h)})}
	snap := run(t, f)
	if v := window(snap, "claude", winFive); v.LimitHit || *v.LeftPct != 5 {
		t.Fatalf("local = %+v, want its own live reading and no hit", v)
	}
	want(t, window(snap, "m4p/claude", winFive), "short", reasonLimit)
	other.LimitHit = nil
	f.readings = map[string]quota.Quota{"claude": mine, "m4p/claude": other}
	want(t, window(run(t, f), "m4p/claude", winFive), "unknown", reasonShort)
	twin := reading(win(5, at(2*h)), nil)
	twin.Account = &account
	g := &fake{now: base, readings: map[string]quota.Quota{"claude": twin, "m4p/claude": twin}, rows: hist("claude", "five_hour", 5, 2*h)}
	snap = run(t, g)
	want(t, window(snap, "claude", winFive), "ample", "")
	want(t, window(snap, "m4p/claude", winFive), "unknown", reasonShort)
	q := reading(win(5, at(2*h)), nil)
	q.UpdatedAt = at(-10 * time.Minute)
	f = one("claude", q, hist("claude", "five_hour", 5, 2*h), []quota.HistorySample{row("claude", "five_hour", -5*time.Minute, 90, 2*h)})
	if v := window(run(t, f), "claude", winFive); v.Verdict != "ample" || *v.LeftPct != 95 {
		t.Fatalf("a newer stored row beat the live reading: %+v", v)
	}
}

func TestAnotherLoginCutsTheStoredHistory(t *testing.T) {
	five := func(live float64, reset time.Duration, stored ...quota.HistorySample) *View {
		f := one("claude", reading(win(live, at(reset)), nil), stored)
		return window(run(t, f), "claude", winFive)
	}
	sample := func(d time.Duration, used float64, reset time.Duration) quota.HistorySample {
		return row("claude", "five_hour", d, used, reset)
	}
	want(t, five(10, 2*h, sample(-3*h, 80, 2*h), sample(-10*time.Minute, 10, 2*h)), "unknown", reasonShort)
	want(t, five(10, 4*h, sample(-3*h, 10, h), sample(-10*time.Minute, 10, 4*h)), "unknown", reasonShort)
	want(t, five(10, 4*h, sample(-3*h, 20, -h), sample(-10*time.Minute, 10, 4*h)), "ample", "")
	want(t, five(2, 4*h, sample(-2*h, 0, 3*h), sample(-30*time.Minute, 0, 4*h+30*time.Minute)), "ample", "")
	want(t, five(78, 2*h, sample(-3*h, 80, 2*h), sample(-time.Minute, 78, 2*h)), "short", "")
}

func TestPoolOrderAndLimitingWindow(t *testing.T) {
	reset := 150 * time.Minute
	f := one("claude", reading(win(36, at(reset)), win(1, at(3*day))), hist("claude", "five_hour", 36, reset))
	if p := pool(run(t, f), "claude", "main"); p.Verdict != "watch" || p.Window != winFive {
		t.Fatalf("watch next to unknown = %+v", p)
	}
	q7 := reading(win(99, ""), win(50, at(3*day)))
	f = one("claude", q7, hist("claude", "seven_day", 50, 3*day))
	if p := pool(run(t, f), "claude", "main"); p.Verdict != "watch" || p.Window != winSeven {
		t.Fatalf("watch next to an unknown with almost nothing left = %+v", p)
	}
	bucket := "seven_day"
	q := reading(win(60, at(reset)), win(1, at(3*day)))
	q.LimitHit = &quota.LimitHit{At: at(-time.Minute), Bucket: &bucket}
	f = one("claude", q, hist("claude", "five_hour", 60, reset))
	if p := pool(run(t, f), "claude", "main"); !p.LimitHit || p.Window != winSeven {
		t.Fatalf("a hit next to short = %+v", p)
	}
	f = one("claude", reading(win(99, at(h)), win(70, at(6*day))), hist("claude", "seven_day", 70, 6*day))
	snap := run(t, f)
	want(t, window(snap, "claude", winSeven), "short", "")
	if p := pool(snap, "claude", "main"); p.Window != winFive {
		t.Fatalf("under 2%% left is the limiting window: %+v", p)
	}
	f = one("claude", reading(win(10, at(2*h)), win(92, at(3*h))), hist("claude", "five_hour", 10, 2*h), hist("claude", "seven_day", 92, 3*h))
	snap = run(t, f)
	if p := pool(snap, "claude", "main"); p.Verdict != "ample" || p.Window != winSeven || !p.Provisional {
		t.Fatalf("lowest cover = %+v", p)
	}
	if window(snap, "claude", winFive).Provisional || !window(snap, "claude", winSeven).Provisional {
		t.Fatal("only weekly windows without two closed cycles are provisional")
	}
}

func TestLimitHitsExpireAndStayInTheirPool(t *testing.T) {
	bucket, until := "fable", at(-time.Second)
	q := reading(win(10, at(h)), nil)
	q.Fable = win(10, at(3*day))
	q.LimitHit = &quota.LimitHit{At: at(-h), Bucket: &bucket}
	snap := run(t, one("claude", q))
	if !pool(snap, "claude", "fable").LimitHit || pool(snap, "claude", "main").LimitHit {
		t.Fatalf("fable hit: %+v / %+v", pool(snap, "claude", "fable"), pool(snap, "claude", "main"))
	}
	q.LimitHit = &quota.LimitHit{At: at(-h), Bucket: &bucket, Until: &until}
	if p := pool(run(t, one("claude", q)), "claude", "fable"); p.LimitHit {
		t.Fatalf("expired hit = %+v", p)
	}
	gpt := quota.AgyClaudeGPTBucket
	a := reading(win(10, at(h)), nil)
	a.ClaudeGPTFiveHour = win(10, at(h))
	a.LimitHit = &quota.LimitHit{At: at(-h), Bucket: &gpt}
	snap = run(t, one("agy", a))
	if !pool(snap, "agy", "claude_gpt").LimitHit || pool(snap, "agy", "main").LimitHit {
		t.Fatalf("claude/gpt hit leaked: %+v", snap)
	}
}

func TestAHitWithoutAnyWindowIsStillShown(t *testing.T) {
	q := reading(nil, nil)
	q.LimitHit = &quota.LimitHit{At: at(-time.Minute)}
	p := pool(run(t, one("muse", q)), "muse", "main")
	if !p.LimitHit || p.Verdict != "short" || p.Window != windowUnknown {
		t.Fatalf("pool = %+v", p)
	}
	q = reading(win(10, at(h)), nil)
	q.LimitHit = &quota.LimitHit{At: at(-time.Minute)}
	snap := run(t, one("claude", q))
	if p := pool(snap, "claude", "main"); p.Window != winFive {
		t.Fatalf("a hit without a bucket marked a window the key lacks: %+v", p)
	}
}

func TestLookbackOfEachWindowClass(t *testing.T) {
	check := func(pool, name string, age time.Duration, reason string) {
		t.Helper()
		q := reading(win(5, at(2*h)), win(5, at(2*h)))
		f := one("claude", q, []quota.HistorySample{row("claude", pool, -age, 5, 2*h)})
		if v := window(run(t, f), "claude", name); v.Reason != reason {
			t.Fatalf("%s at %s = %+v", name, age, v)
		}
	}
	check("five_hour", winFive, 33*h, "")
	check("five_hour", winFive, 35*h, reasonShort)
	check("seven_day", winSeven, 20*day, "")
	check("seven_day", winSeven, 22*day, reasonShort)
}

func TestAFailedHistoryReadIsNeverAmpleAndIsRetriedOnceAMinute(t *testing.T) {
	f := one("codex", reading(win(0, ""), nil))
	f.err = errors.New("locked")
	s := f.service()
	want(t, window(snapshot(t, s, f.readings), "codex", winFive), "unknown", reasonHistory)
	f.err = nil
	f.now = base.Add(59 * time.Second)
	want(t, window(snapshot(t, s, f.readings), "codex", winFive), "unknown", reasonHistory)
	if f.queries != 1 {
		t.Fatalf("queries = %d within a minute of a failure", f.queries)
	}
	f.now = base.Add(61 * time.Second)
	want(t, window(snapshot(t, s, f.readings), "codex", winFive), "ample", "unstarted")
}

func TestAPanickingReaderDoesNotStickOrBreakTheRoute(t *testing.T) {
	f := one("codex", reading(win(0, ""), nil))
	s := f.service()
	read := s.Samples
	s.Samples = func(context.Context, time.Time) ([]quota.HistorySample, error) { panic("reader") }
	want(t, window(snapshot(t, s, f.readings), "codex", winFive), "unknown", reasonHistory)
	s.Samples = read
	f.now = base.Add(61 * time.Second)
	want(t, window(snapshot(t, s, f.readings), "codex", winFive), "ample", "unstarted")
}

func TestAPanickingForecastGivesUnknown(t *testing.T) {
	f := one("codex", reading(win(0, ""), nil))
	s := f.service()
	s.Evaluate = func([]forecast.Sample, time.Time, forecast.Config, bool) forecast.Reading { panic("forecast") }
	want(t, window(snapshot(t, s, f.readings), "codex", winFive), "unknown", reasonBroken)
	s.Evaluate = nil
	f.now = base.Add(61 * time.Second)
	want(t, window(snapshot(t, s, f.readings), "codex", winFive), "ample", "unstarted")
}

func TestResultIsCachedUntilANewReadingOrAMinute(t *testing.T) {
	f := one("claude", reading(win(10, at(2*h)), nil), hist("claude", "five_hour", 10, 2*h))
	s := f.service()
	snapshot(t, s, f.readings)
	f.now = base.Add(30 * time.Second)
	if v := window(snapshot(t, s, f.readings), "claude", winFive); f.queries != 1 || *v.ReadingAge != 30 {
		t.Fatalf("queries = %d, view = %+v", f.queries, v)
	}
	f.readings = map[string]quota.Quota{"claude": reading(win(11, at(2*h)), nil)}
	if v := window(snapshot(t, s, f.readings), "claude", winFive); f.queries != 2 || *v.LeftPct != 89 {
		t.Fatalf("queries = %d, view = %+v", f.queries, v)
	}
	f.now = base.Add(2 * time.Minute)
	snapshot(t, s, f.readings)
	if f.queries != 3 {
		t.Fatalf("queries = %d after the cache expired", f.queries)
	}
}

func TestASlowHistoryReadHoldsNeitherTheRouteNorTheNextOne(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	q := reading(win(0, ""), nil)
	q.LimitHit = &quota.LimitHit{At: at(-time.Minute)}
	f := &fake{now: base, readings: map[string]quota.Quota{"codex": reading(win(0, ""), nil), "grok": q}}
	s := f.service()
	s.Samples = func(context.Context, time.Time) ([]quota.HistorySample, error) {
		<-release
		return nil, nil
	}
	s.Wait = 0
	for range 2 {
		got := make(chan map[string]any, 1)
		go func() { got <- snapshot(t, s, f.readings) }()
		select {
		case snap := <-got:
			want(t, window(snap, "codex", winFive), "unknown", reasonLoading)
			want(t, window(snap, "grok", winFive), "short", reasonLimit)
		case <-time.After(5 * time.Second):
			t.Fatal("the route waited for the history read")
		}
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
				if _, err := insert.Exec(key, p, used, five.Format(stamp), 80*when.Sub(week.Add(-7*day)).Hours()/(7*24), week.Format(stamp), when.Format(stamp)); err != nil {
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
		five, week := base.Truncate(5*time.Hour).Add(5*time.Hour), base.Truncate(7*24*time.Hour).Add(7*24*time.Hour)
		weekUsed := 80 * base.Sub(week.Add(-7*24*time.Hour)).Hours() / (7 * 24)
		q := reading(win(80*base.Sub(five.Add(-5*time.Hour)).Hours()/5, five.Format(stamp)), win(weekUsed, week.Format(stamp)))
		q.Fable = win(weekUsed, week.Format(stamp))
		readings[key] = q
	}
	now := base
	s := &Service{Readings: func() (map[string]quota.Quota, map[string]bool) { return readings, nil }, Samples: cache.SamplesSince, Now: func() time.Time { return now }, Wait: time.Minute}
	s.Wait = 0
	timed := func() (time.Duration, string) {
		start := time.Now()
		snap := snapshot(t, s, readings)
		return time.Since(start), window(snap, "codex:a", winSeven).Reason
	}
	cold, coldReason := timed()
	loaded := time.Now()
	for s.state().results == nil {
		time.Sleep(time.Millisecond)
	}
	load := time.Since(loaded)
	warm, _ := timed()
	now = base.Add(2 * time.Minute)
	all, allReason := timed()
	time.Sleep(200 * time.Millisecond)
	changed := readings["claude"]
	changed.UpdatedAt = at(time.Second)
	readings["claude"] = changed
	now = base.Add(2*time.Minute + time.Second)
	single, _ := timed()
	t.Logf("rows=%d cold=%s(%s) load=+%s cached=%s allExpired=%s(%q) oneChanged=%s", rows, cold, coldReason, load, warm, all, allReason, single)
	for _, d := range []time.Duration{cold, warm, all, single} {
		if d > time.Second {
			t.Fatalf("the route took %s", d)
		}
	}
}
