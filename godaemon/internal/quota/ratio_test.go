package quota

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaratio"
)

type ratioEnv struct {
	*testEnv
	now  time.Time
	sent []map[string]any
}

func newRatioEnv(t *testing.T) *ratioEnv {
	e := &ratioEnv{testEnv: newTestEnv(t), now: time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)}
	real := clock
	t.Cleanup(func() { clock = real })
	clock = func() time.Time { return e.now }
	e.s.emit = func(_ string, payload map[string]any) { e.sent = append(e.sent, payload) }
	return e
}

func (e *ratioEnv) read(base, source string, five, week float64) Quota {
	q := Quota{
		FiveHour:  &Window{UsedPct: five, ResetsAt: strp("2026-12-27T05:00:00Z")},
		SevenDay:  &Window{UsedPct: week, ResetsAt: strp("2026-12-30T05:00:00Z")},
		UpdatedAt: stampAt(e.now), Source: source, Plan: strp("pro"),
	}
	if base == "agy" {
		q.ClaudeGPTFiveHour = &Window{UsedPct: five, ResetsAt: q.FiveHour.ResetsAt}
		q.ClaudeGPTWeekly = &Window{UsedPct: week / 2, ResetsAt: q.SevenDay.ResetsAt}
	}
	return q
}

func (e *ratioEnv) rows(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow("SELECT count(*) FROM quota_samples").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *ratioEnv) shown(t *testing.T, key, field string) *WeekRatio {
	t.Helper()
	raw, err := json.Marshal(e.s.Snapshot([]string{LocalHost})["kinds"].(map[string]any)[key].(map[string]any)[field])
	if err != nil {
		t.Fatal(err)
	}
	var r *WeekRatio
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSamplesAreStoredOnlyWhenAUsedValueChanges(t *testing.T) {
	e := newRatioEnv(t)
	step := func(q Quota, want int) {
		t.Helper()
		e.s.Set(LocalHost, "codex", q)
		if got := e.rows(t); got != want {
			t.Fatalf("%d samples, want %d", got, want)
		}
		e.now = e.now.Add(5 * time.Minute)
	}
	step(e.read("codex", "codex-app-server", 10, 20), 1)
	step(e.read("codex", "codex-app-server", 10, 20), 1)
	step(e.read("codex", "codex-app-server", 12, 20), 2)
	onlyWeek := e.read("codex", "codex-statusline", 0, 25)
	onlyWeek.FiveHour = nil
	step(onlyWeek, 3)
	noReset := e.read("codex", "codex-app-server", 0, 26)
	noReset.FiveHour, noReset.SevenDay.ResetsAt = nil, nil
	step(noReset, 4)
	e.s.Set(LocalHost, "agy", e.read("agy", "agy-usage", 10.5, 20.5))
	if got := e.rows(t); got != 6 {
		t.Fatalf("agy must add one sample per pool, got %d rows", got)
	}
}

func TestTheRatioIsShownAndSentOnlyWhenItChanges(t *testing.T) {
	e := newRatioEnv(t)
	e.s.Set(LocalHost, "agy", e.read("agy", "agy-usage", 10.5, 20.5))
	e.now = e.now.Add(time.Hour)
	e.s.Set(LocalHost, "agy", e.read("agy", "agy-usage", 50.5, 30.5))
	refresh := func(want int) {
		t.Helper()
		e.sent = nil
		if err := e.s.RefreshRatios(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(e.sent) != want {
			t.Fatalf("%d events, want %d", len(e.sent), want)
		}
	}
	if e.shown(t, "agy", "week_ratio") != nil {
		t.Fatal("a ratio before the first estimate")
	}
	refresh(1)
	if e.sent[0]["kind"] != "agy" || e.sent[0]["quota"].(map[string]any)["week_ratio"].(WeekRatio).Value != 4 {
		t.Fatalf("event %v", e.sent[0])
	}
	first := e.shown(t, "agy", "week_ratio")
	if first == nil || first.Value != 4 || first.Low > 4 || first.High < 4 || first.At == "" {
		t.Fatalf("main pool %+v", first)
	}
	if c := e.shown(t, "agy", "claude_gpt_week_ratio"); c == nil || c.Value != 8 {
		t.Fatalf("claude/gpt pool %+v", c)
	}
	e.now = e.now.Add(RatioEvery)
	refresh(0)
	if again := e.shown(t, "agy", "week_ratio"); *again != *first {
		t.Fatalf("%+v became %+v", first, again)
	}
	var cached string
	if err := e.db.QueryRow("SELECT quota_json FROM quota_cache WHERE key='agy'").Scan(&cached); err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal([]byte(cached), &stored); err != nil || stored["week_ratio"] != nil {
		t.Fatalf("the cache must not hold the ratio: %v %v", stored["week_ratio"], err)
	}

	e.now = e.now.Add(time.Hour)
	e.sent = nil
	if err := e.s.RefreshRatios(t.Context()); err != nil || len(e.sent) != 0 {
		t.Fatal(err, e.sent)
	}
	e.now = e.now.Add(quotaratio.Keep)
	refresh(1)
	if e.sent[0]["quota"].(map[string]any)["stale"] != true {
		t.Fatal("an old reading must stay stale in the event")
	}
	if e.shown(t, "agy", "week_ratio") != nil {
		t.Fatal("the ratio must go when its samples are too old")
	}
	e.now = e.now.Add(SampleKeep)
	refresh(0)
	if got := e.rows(t); got != 0 {
		t.Fatalf("%d samples older than 30 days are left", got)
	}
}

func TestAnAccountWithoutAFiveHourWindowShowsNoRatio(t *testing.T) {
	e := newRatioEnv(t)
	e.s.ratios[sampleKey{"codex", poolMain}] = WeekRatio{Value: 6.5, Low: 6, High: 7}
	q := e.read("codex", "codex-app-server", 10, 20)
	q.FiveHour = nil
	e.s.Set(LocalHost, "codex", q)
	if r := e.shown(t, "codex", "week_ratio"); r != nil {
		t.Fatalf("%+v", r)
	}
}

func TestReadingsThatFlipBetweenLaggingServersAreStoredOnce(t *testing.T) {
	e := newRatioEnv(t)
	for i := range 10 {
		five, week := 65.63, 14.34
		if i%2 == 1 {
			five, week = 65.92, 15.05
		}
		e.s.Set(LocalHost, "agy", e.read("agy", "agy-usage", five, week))
		e.now = e.now.Add(time.Minute)
	}
	if got := e.rows(t); got != 4 {
		t.Fatalf("%d rows for two pairs in two pools", got)
	}
}

func TestAPlanWithoutAFiveHourLimitShowsNoRatioButKeepsWeeklySamples(t *testing.T) {
	e := newRatioEnv(t)
	e.s.SetClaudeQuotaRules([]string{"cc0"}, nil)
	e.s.ratios[sampleKey{"claude", poolMain}] = WeekRatio{Value: 13, Low: 12, High: 14}
	e.s.Set(LocalHost, "claude", e.read("claude", "statusline", 10, 20))
	if r := e.shown(t, "claude", "week_ratio"); r != nil {
		t.Fatalf("%+v shown for a plan without a five-hour limit", r)
	}
	pools := poolsOf(t, e, "claude")
	if len(pools[poolSevenDay]) != 1 || len(pools) != 1 {
		t.Fatalf("the weekly reading must still be sampled, pools %v", pools)
	}
}

func TestAFailedSampleWriteLeavesTheQuotaAlone(t *testing.T) {
	e := newRatioEnv(t)
	if _, err := e.db.Exec("ALTER TABLE quota_samples RENAME TO away"); err != nil {
		t.Fatal(err)
	}
	e.s.Set(LocalHost, "codex", e.read("codex", "codex-app-server", 10, 20))
	if got := e.get(t, "codex").FiveHour.UsedPct; got != 10 || len(e.sent) != 1 {
		t.Fatalf("used %v, %d events", got, len(e.sent))
	}
	var key string
	if err := e.db.QueryRow("SELECT key FROM quota_cache").Scan(&key); err != nil {
		t.Fatal(err)
	}
	if err := e.s.RefreshRatios(t.Context()); err == nil {
		t.Fatal("a missing table must be reported")
	}
	if _, err := e.db.Exec("ALTER TABLE away RENAME TO quota_samples"); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(time.Minute)
	e.s.Set(LocalHost, "codex", e.read("codex", "codex-app-server", 10, 20))
	if e.rows(t) != 1 {
		t.Fatal("the sample must be stored once writing works again")
	}
}
