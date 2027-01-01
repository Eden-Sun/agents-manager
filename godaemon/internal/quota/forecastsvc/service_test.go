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
	var out []quota.HistorySample
	for d := -2 * h; d < 0; d += 30 * time.Minute {
		out = append(out, row(key, pool, d, used, reset))
	}
	return out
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
	f.rows = []quota.HistorySample{row("claude", "five_hour", -time.Hour, 20, 2*h), row("claude", "five_hour", -30*time.Minute, 20, 2*h)}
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
	run30 := func(from time.Duration, used float64, reset time.Duration) []quota.HistorySample {
		var out []quota.HistorySample
		for d := from; d < -30*time.Minute; d += 30 * time.Minute {
			out = append(out, sample(d, used, reset))
		}
		return out
	}
	then := func(from []quota.HistorySample, more ...quota.HistorySample) []quota.HistorySample {
		return append(from, more...)
	}
	m := time.Minute
	want(t, five(10, 2*h, then(run30(-150*m, 20, 2*h), sample(-10*m, 10, 2*h))...), "unknown", "anomaly")
	want(t, five(10, 4*h, then(run30(-150*m, 10, h), sample(-10*m, 10, 4*h))...), "unknown", reasonShort)
	want(t, five(10, 4*h, then(run30(-150*m, 10, -20*m), sample(-10*m, 10, 4*h))...), "ample", "")
	want(t, five(0, 4*h+30*m, then(run30(-150*m, 0, 3*h), sample(-30*m, 0, 4*h))...), "ample", "")
	idle := one("claude", reading(nil, win(0.5, at(3*day))), []quota.HistorySample{
		row("claude", "seven_day", -90*m, 0, 2*day), row("claude", "seven_day", -60*m, 0, 3*day), row("claude", "seven_day", -30*m, 0, 3*day)})
	want(t, window(run(t, idle), "claude", winSeven), "ample", "")
	want(t, five(10, 2*h+8*m, then(run30(-150*m, 10, 2*h), sample(-10*m, 10, 2*h))...), "ample", "")
	quirk := reading(win(0, at(0)), nil)
	f := one("claude", quirk, hist("claude", "five_hour", 10, 2*h))
	if v := window(run(t, f), "claude", winFive); v.Reason == reasonShort || *v.HistoryHours < 1 {
		t.Fatalf("a reset equal to the observation cut the history: %+v", v)
	}
}

func TestPoolOrderAndLimitingWindow(t *testing.T) {
	reset := 150 * time.Minute
	f := one("claude", reading(win(36, at(reset)), win(1, at(3*day))), hist("claude", "five_hour", 36, reset))
	if p := pool(run(t, f), "claude", "main"); p.Verdict != "watch" || p.Window != winFive {
		t.Fatalf("watch next to unknown = %+v", p)
	}
	q7 := reading(win(99, ""), win(50, at(3*day)))
	seen := at(-3 * h)
	q7.FiveHour.ObservedAt = &seen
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
	check := func(pool, name string, age time.Duration, closed int) {
		t.Helper()
		q := reading(win(5, at(2*h)), win(5, at(2*h)))
		f := one("claude", q, []quota.HistorySample{row("claude", pool, -age, 5, -age+h)})
		if v := window(run(t, f), "claude", name); *v.ClosedWindows != closed {
			t.Fatalf("%s at %s = %+v", name, age, v)
		}
	}
	check("five_hour", winFive, 33*h, 1)
	check("five_hour", winFive, 35*h, 0)
	check("seven_day", winSeven, 20*day, 1)
	check("seven_day", winSeven, 22*day, 0)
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

func TestEachWindowHasItsOwnAge(t *testing.T) {
	q := reading(win(0, ""), win(1, at(3*day)))
	seen := at(-40 * time.Minute)
	q.FiveHour.ObservedAt = &seen
	f := one("claude", q, hist("claude", "seven_day", 1, 3*day))
	snap := run(t, f)
	want(t, window(snap, "claude", winFive), "unknown", reasonStale)
	want(t, window(snap, "claude", winSeven), "ample", "")
	seen = at(-quota.StaleAfter + 30*time.Second)
	s := f.service()
	want(t, window(snapshot(t, s, f.readings), "claude", winFive), "ample", "unstarted")
	f.now = base.Add(45 * time.Second)
	want(t, window(snapshot(t, s, f.readings), "claude", winFive), "unknown", reasonStale)
}

func TestAPanicInOneWindowLeavesTheOthersCurrent(t *testing.T) {
	f := one("claude", reading(win(10, at(2*h)), win(1, at(3*day))), hist("claude", "seven_day", 1, 3*day))
	s := f.service()
	calls := 0
	s.Evaluate = func(x []forecast.Sample, now time.Time, cfg forecast.Config, hit bool) forecast.Reading {
		if cfg.Class == forecast.Pool5h {
			calls++
			panic("five")
		}
		return forecast.Evaluate(x, now, cfg, hit)
	}
	snapshot(t, s, f.readings)
	snapshot(t, s, f.readings)
	if calls != 1 {
		t.Fatalf("a failed window was recomputed %d times for one reading", calls)
	}
	f.readings = map[string]quota.Quota{"claude": reading(win(10, at(2*h)), win(99, at(3*day)))}
	snap := snapshot(t, s, f.readings)
	want(t, window(snap, "claude", winSeven), "short", "remaining_under_2")
	want(t, window(snap, "claude", winFive), "unknown", reasonBroken)
}

func TestAfterTheFirstLoadASlowReadStillAnswersFromMemory(t *testing.T) {
	f := one("claude", reading(win(10, at(2*h)), nil), hist("claude", "five_hour", 10, 2*h))
	s := f.service()
	snapshot(t, s, f.readings)
	release := make(chan struct{})
	defer close(release)
	s.Samples = func(context.Context, time.Time) ([]quota.HistorySample, error) {
		<-release
		return nil, nil
	}
	s.Wait = 0
	f.readings = map[string]quota.Quota{"claude": reading(win(11, at(2*h)), nil)}
	start := time.Now()
	snap := snapshot(t, s, f.readings)
	if took := time.Since(start); took > 250*time.Millisecond {
		t.Fatalf("the route waited %s", took)
	}
	want(t, window(snap, "claude", winFive), "ample", "")
}

func TestAFailedReadKeepsTheHistoryInMemory(t *testing.T) {
	f := one("claude", reading(win(10, at(2*h)), nil), hist("claude", "five_hour", 10, 2*h))
	s := f.service()
	snapshot(t, s, f.readings)
	f.err = errors.New("locked")
	f.now = base.Add(2 * time.Minute)
	f.readings["codex"] = reading(win(10, at(2*h)), nil)
	snap := snapshot(t, s, f.readings)
	want(t, window(snap, "claude", winFive), "ample", "")
	want(t, window(snap, "codex", winFive), "unknown", reasonHistory)
	queries := f.queries
	if _, started := s.start(context.Background(), nil, base); started || f.queries != queries {
		t.Fatalf("a request that began before the failure read again: %d", f.queries)
	}
}

func TestTheCacheNoticesTheStaleFlagAndANewHit(t *testing.T) {
	f := one("claude", reading(win(10, at(2*h)), nil), hist("claude", "five_hour", 10, 2*h))
	s := f.service()
	want(t, window(snapshot(t, s, f.readings), "claude", winFive), "ample", "")
	f.stale = map[string]bool{"claude": true}
	want(t, window(snapshot(t, s, f.readings), "claude", winFive), "unknown", reasonStale)
	f.stale = nil
	want(t, window(snapshot(t, s, f.readings), "claude", winFive), "ample", "")
	q := f.readings["claude"]
	q.LimitHit = &quota.LimitHit{At: at(-time.Minute)}
	f.readings = map[string]quota.Quota{"claude": q}
	want(t, window(snapshot(t, s, f.readings), "claude", winFive), "short", reasonLimit)
}

func TestLaterReadsOverlapKeepAndPrune(t *testing.T) {
	f := one("claude", reading(win(10, at(2*h)), nil), hist("claude", "five_hour", 10, 2*h))
	s := f.service()
	held := func() int {
		q := f.readings["claude"]
		q.UpdatedAt = f.now.Format(stamp)
		f.readings = map[string]quota.Quota{"claude": q}
		snapshot(t, s, f.readings)
		return len(s.state().rows["claude"])
	}
	first := held()
	f.rows = append(f.rows, row("claude", "five_hour", -45*time.Minute, 10, 2*h))
	f.now = base.Add(2 * time.Minute)
	if got := held(); got != first+1 {
		t.Fatalf("a row written late was missed or older rows dropped: %d then %d", first, got)
	}
	samples := func() int { return len(s.state().streams["claude"][forecast.LogicalFiveHour].Samples) }
	all := samples()
	f.rows[0].FiveUsed = 9
	f.now = base.Add(4 * time.Minute)
	f.rows[0].At = at(-20 * time.Minute)
	f.rows = append(f.rows, row("claude", "five_hour", -45*time.Minute, 11, 2*h))
	held()
	if got := samples(); got != all+1 || all < 5 {
		t.Fatalf("a changed row lost older samples: %d then %d", all, got)
	}
	f.now = base.Add(22 * day)
	f.rows = append(f.rows, row("claude", "five_hour", 22*day-time.Minute, 10, 22*day+2*h))
	if got := held(); got != 1 {
		t.Fatalf("rows older than the lookback were kept: %d", got)
	}
}

func TestHitsCoverTheirOwnWindow(t *testing.T) {
	for bucket, name := range map[string]string{
		"five_hour": winFive, quota.AgyGeminiBucket: winFive, "seven_day": winSeven, quota.AgyGeminiWeeklyBucket: winSeven,
		"fable": winFable, quota.AgyClaudeGPTBucket: winGPTFive, quota.AgyClaudeGPTWeeklyBucket: winGPTWeekly,
	} {
		for _, w := range windows {
			if got := hitCovers(&bucket, w.name); got != (w.name == name) {
				t.Fatalf("hit %s covers %s = %t", bucket, w.name, got)
			}
		}
	}
	q := reading(nil, nil)
	until := at(-time.Second)
	q.LimitHit = &quota.LimitHit{At: at(-h), Until: &until}
	if p := pool(run(t, one("muse", q)), "muse", "main"); p.LimitHit {
		t.Fatalf("an expired hit without windows = %+v", p)
	}
}

func TestUnknownNextToAmpleIsUnknown(t *testing.T) {
	snap := run(t, one("codex", reading(win(0, ""), win(1, at(3*day)))))
	if p := pool(snap, "codex", "main"); p.Verdict != "unknown" {
		t.Fatalf("pool = %+v", p)
	}
}

func TestCoveredHistoryCountsNotOnlyItsAge(t *testing.T) {
	f := one("claude", reading(win(20, at(2*h)), nil), []quota.HistorySample{row("claude", "five_hour", -30*h, 20, -29*h)})
	want(t, window(run(t, f), "claude", winFive), "unknown", reasonShort)
	q := reading(win(99, ""), nil)
	want(t, window(run(t, one("claude", q)), "claude", winFive), "short", "remaining_under_2")
}

func TestMinimumHistoryCountsTimeWithoutAChange(t *testing.T) {
	five := func(stored ...quota.HistorySample) *View {
		return window(run(t, one("claude", reading(win(20, at(2*h)), nil), stored)), "claude", winFive)
	}
	sample := func(d, reset time.Duration) quota.HistorySample { return row("claude", "five_hour", d, 20, reset) }
	want(t, five(sample(-3*h, 2*h), sample(-2*h, 2*h)), "ample", "")
	want(t, five(sample(-30*h, -29*h)), "unknown", reasonShort)
	want(t, five(sample(-30*h, -29*h), sample(-29*h-30*time.Minute, -29*h)), "ample", "")
	want(t, five(sample(-2*h, 2*h)), "ample", "")
	want(t, five(sample(-30*time.Minute, 2*h), sample(-20*time.Minute, 2*h)), "unknown", reasonShort)
	weekly := one("claude", reading(nil, win(20, at(3*day))), []quota.HistorySample{
		row("claude", "seven_day", -82*h, 20, 3*day), row("claude", "seven_day", -41*h, 20, 3*day)})
	want(t, window(run(t, weekly), "claude", winSeven), "ample", "")
	codex := one("codex", reading(win(10, at(h)), nil), []quota.HistorySample{
		row("codex", "main", -4*h, 10, h), row("codex", "main", -2*h, 10, h)})
	want(t, window(run(t, codex), "codex", winFive), "ample", "")
}

func TestHistoryOutsideTheLookbackIsNoHistory(t *testing.T) {
	f := one("claude", reading(win(0, ""), nil), hist("claude", "five_hour", 10, 2*h))
	s := f.service()
	snapshot(t, s, f.readings)
	f.err = errors.New("locked")
	f.now = base.Add(22 * day)
	q := reading(win(0, ""), nil)
	q.UpdatedAt = f.now.Format(stamp)
	f.readings = map[string]quota.Quota{"claude": q}
	want(t, window(snapshot(t, s, f.readings), "claude", winFive), "unknown", reasonHistory)
	f.err = nil
	f.now = f.now.Add(2 * time.Minute)
	f.rows = append(f.rows, row("codex", "five_hour", 22*day, 1, 22*day+2*h))
	snapshot(t, s, f.readings)
	if _, held := s.state().streams["claude"]; held {
		t.Fatalf("streams without samples were kept: %v", s.state().streams["claude"])
	}
}

func TestAppendedLateAndChangedRowsMatchARebuild(t *testing.T) {
	five := func(d time.Duration, used float64) quota.HistorySample {
		return row("claude", "five_hour", d, used, 2*h)
	}
	used := func(st *state) []float64 {
		var out []float64
		for _, x := range st.streams["claude"][forecast.LogicalFiveHour].Samples {
			out = append(out, x.Used)
		}
		return out
	}
	horizon := base.Add(-historyLong)
	st := merged(&state{}, []quota.HistorySample{five(-3*h, 1), five(-2*h, 2)}, horizon)
	for _, step := range []struct {
		add  quota.HistorySample
		want []float64
	}{
		{five(-h, 3), []float64{1, 2, 3}},
		{five(-150*time.Minute, 4), []float64{1, 4, 2, 3}},
		{five(-2*h, 5), []float64{1, 4, 5, 3}},
		{five(-h, 7), []float64{1, 4, 5, 7}},
	} {
		st = merged(st, []quota.HistorySample{step.add}, horizon)
		if got := used(st); !slices.Equal(got, step.want) {
			t.Fatalf("after %s: %v, want %v", step.add.At, got, step.want)
		}
	}
	st.pruned = base
	st = merged(st, []quota.HistorySample{five(0, 6)}, base.Add(-150*time.Minute))
	if got := used(st); !slices.Equal(got, []float64{4, 5, 7, 6}) {
		t.Fatalf("horizon trim on append: %v", got)
	}
	week := row("claude", "seven_day", 30*h, 1, 3*day)
	st = merged(st, []quota.HistorySample{week}, base.Add(20*h))
	st.pruned = time.Time{}
	st = merged(st, nil, base.Add(20*h))
	if _, held := st.streams["claude"][forecast.LogicalFiveHour]; held || len(st.streams["claude"]) != 1 {
		t.Fatalf("an emptied stream was kept: %v", st.streams["claude"])
	}
}

func TestHistoryInMemoryExpiresSixHoursAfterTheLastGoodRead(t *testing.T) {
	f := one("claude", reading(nil, win(1, at(3*day))), hist("claude", "seven_day", 1, 3*day))
	s := f.service()
	snapshot(t, s, f.readings)
	f.err = errors.New("locked")
	judged := func(after time.Duration) *View {
		f.now = base.Add(after)
		q := reading(nil, win(1, at(3*day)))
		q.UpdatedAt = f.now.Format(stamp)
		f.readings = map[string]quota.Quota{"claude": q}
		return window(snapshot(t, s, f.readings), "claude", winSeven)
	}
	want(t, judged(6*h), "ample", "")
	want(t, judged(6*h+time.Minute), "unknown", reasonHistory)
}

func TestAfterAPauseASlowReadDoesNotUseExpiredHistory(t *testing.T) {
	f := one("claude", reading(nil, win(1, at(3*day))), hist("claude", "seven_day", 1, 3*day))
	s := f.service()
	snapshot(t, s, f.readings)
	f.now = base.Add(7 * h)
	q := reading(nil, win(1, at(3*day)))
	q.UpdatedAt = f.now.Format(stamp)
	f.readings = map[string]quota.Quota{"claude": q}
	release := make(chan struct{})
	read := s.Samples
	s.Samples = func(ctx context.Context, since time.Time) ([]quota.HistorySample, error) {
		<-release
		return read(ctx, since)
	}
	s.Wait = 0
	want(t, window(snapshot(t, s, f.readings), "claude", winSeven), "unknown", reasonLoading)
	s.Wait = time.Minute
	close(release)
	want(t, window(snapshot(t, s, f.readings), "claude", winSeven), "ample", "")
}

func TestAPanickingMergeRecordsNoRows(t *testing.T) {
	horizon := base.Add(-historyLong)
	st := merged(&state{}, []quota.HistorySample{row("claude", "five_hour", -2*h, 1, 2*h)}, horizon)
	kept := st.streams["claude"]
	st.streams = map[string]map[string]*forecast.LogicalStream{"claude": {forecast.LogicalSevenDay: nil}}
	late := row("claude", "five_hour", -h, 2, 2*h)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the merge did not panic")
			}
		}()
		merged(st, []quota.HistorySample{late}, horizon)
	}()
	st.streams = map[string]map[string]*forecast.LogicalStream{"claude": kept}
	st = merged(st, []quota.HistorySample{late}, horizon)
	if got := len(st.streams["claude"][forecast.LogicalFiveHour].Samples); got != 2 {
		t.Fatalf("samples after the panic = %d, want 2", got)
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
	keys := []string{"claude", "claude:a", "claude:b", "claude:c", "claude:d", "codex", "codex:a", "codex:b", "codex:c", "agy", "agy:a", "agy:b", "grok", "grok:a"}
	tx, err := rw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	insert, err := tx.Prepare(`INSERT INTO quota_samples (key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at) VALUES (?, ?, '', ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	const step = 10 * time.Minute
	const span = 21 * 24 * time.Hour
	rows := 0
	for _, key := range keys {
		for _, p := range []string{"main", "fable"} {
			for d := -span; d < 0; d += step {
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
	recent, err := rw.Prepare(`INSERT INTO quota_samples (key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at) VALUES (?, ?, '', ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	var worst time.Duration
	loading := 0
	for i := 1; i <= 20; i++ {
		now = base.Add(2*time.Minute + time.Duration(i)*20*time.Second)
		five, week := base.Truncate(5*time.Hour).Add(5*time.Hour), base.Truncate(7*24*time.Hour).Add(7*24*time.Hour)
		for _, key := range keys {
			q := readings[key]
			q.UpdatedAt = now.Format(stamp)
			readings[key] = q
			for _, p := range []string{"main", "fable"} {
				if _, err := recent.Exec(key, p, q.FiveHour.UsedPct, five.Format(stamp), q.SevenDay.UsedPct, week.Format(stamp), q.UpdatedAt); err != nil {
					t.Fatal(err)
				}
			}
		}
		took, reason := timed()
		worst = max(worst, took)
		if reason == reasonLoading {
			loading++
		}
		time.Sleep(50 * time.Millisecond)
	}
	if loading > 0 {
		t.Fatalf("%d of 20 reads with new rows said the history was loading", loading)
	}
	t.Logf("newRowsEveryKey worst=%s", worst)
	t.Logf("rows=%d cold=%s(%s) load=+%s cached=%s allExpired=%s(%q) oneChanged=%s", rows, cold, coldReason, load, warm, all, allReason, single)
	for _, d := range []time.Duration{cold, warm, all, single} {
		if d > time.Second {
			t.Fatalf("the route took %s", d)
		}
	}
}
