package quota

import (
	"testing"
	"time"
)

func poolsOf(t *testing.T, e *ratioEnv, identity string) map[string][]HistorySample {
	t.Helper()
	h, err := e.s.History(t.Context(), identity, e.now.Add(-48*time.Hour), e.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]HistorySample{}
	for _, s := range h.Samples {
		out[s.Pool] = append(out[s.Pool], s)
	}
	return out
}

func TestDefaultClaudeFableOnlyGetsSamples(t *testing.T) {
	e := newRatioEnv(t)
	fableOnly := func(used float64) Quota {
		return Quota{
			Fable:     &Window{UsedPct: used, ResetsAt: strp("2026-12-31T05:00:00Z")},
			UpdatedAt: stampAt(e.now),
			Source:    "claude-statusline",
			Plan:      strp("max"),
		}
	}
	e.s.Set(LocalHost, "claude", fableOnly(2))
	if got := e.rows(t); got != 1 {
		t.Fatalf("a fable-only reading must sample once, got %d rows", got)
	}
	e.now = e.now.Add(5 * time.Minute)
	e.s.Set(LocalHost, "claude", fableOnly(2))
	if got := e.rows(t); got != 1 {
		t.Fatalf("an unchanged reading inside the heartbeat must not sample, got %d rows", got)
	}
	e.now = e.now.Add(5 * time.Minute)
	e.s.Set(LocalHost, "claude", fableOnly(3))
	if got := e.rows(t); got != 2 {
		t.Fatalf("a changed fable value must sample, got %d rows", got)
	}
	pools := poolsOf(t, e, "claude")
	if len(pools["fable"]) != 2 || len(pools) != 1 {
		t.Fatalf("history pools %v", pools)
	}
}

func TestSamplerThrottlesAndHeartbeats(t *testing.T) {
	e := newRatioEnv(t)
	fiveOnly := func(used float64, reset string) Quota {
		return Quota{
			FiveHour:  &Window{UsedPct: used, ResetsAt: strp(reset)},
			UpdatedAt: stampAt(e.now),
			Source:    "codex-statusline",
			Plan:      strp("plus"),
		}
	}
	e.s.Set(LocalHost, "codex", fiveOnly(10, "2026-12-27T06:00:00Z"))
	e.now = e.now.Add(2 * time.Minute)
	e.s.Set(LocalHost, "codex", fiveOnly(20, "2026-12-27T06:00:00Z"))
	if got := e.rows(t); got != 1 {
		t.Fatalf("a change inside 5 minutes must be throttled, got %d rows", got)
	}
	e.now = e.now.Add(4 * time.Minute)
	e.s.Set(LocalHost, "codex", fiveOnly(20, "2026-12-27T06:00:00Z"))
	if got := e.rows(t); got != 2 {
		t.Fatalf("a change after 5 minutes must sample, got %d rows", got)
	}
	e.now = e.now.Add(29 * time.Minute)
	e.s.Set(LocalHost, "codex", fiveOnly(20, "2026-12-27T06:00:00Z"))
	if got := e.rows(t); got != 2 {
		t.Fatalf("an unchanged reading before 30 minutes must not sample, got %d rows", got)
	}
	e.now = e.now.Add(time.Minute)
	e.s.Set(LocalHost, "codex", fiveOnly(20, "2026-12-27T06:00:00Z"))
	if got := e.rows(t); got != 3 {
		t.Fatalf("an unchanged reading at 30 minutes must heartbeat, got %d rows", got)
	}
}

func TestHistorySegmentsSplitOnReset(t *testing.T) {
	e := newRatioEnv(t)
	weekOnly := func(used float64, reset string) Quota {
		return Quota{
			SevenDay:  &Window{UsedPct: used, ResetsAt: strp(reset)},
			UpdatedAt: stampAt(e.now),
			Source:    "claude-statusline",
			Plan:      strp("max"),
		}
	}
	e.s.Set(LocalHost, "cc1", weekOnly(10, "2027-01-03T00:00:00Z"))
	e.now = e.now.Add(6 * time.Minute)
	e.s.Set(LocalHost, "cc1", weekOnly(30, "2027-01-03T00:00:00Z"))
	e.now = e.now.Add(6 * time.Minute)
	e.s.Set(LocalHost, "cc1", weekOnly(5, "2027-01-10T00:00:00Z"))
	h, err := e.s.History(t.Context(), "cc1", e.now.Add(-time.Hour), e.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var segs []HistorySegment
	for _, s := range h.Segments {
		if s.Pool == poolSevenDay {
			segs = append(segs, s)
		}
	}
	if len(segs) != 2 {
		t.Fatalf("a reset inside the range must split segments, got %+v", h.Segments)
	}
	if segs[0].DeltaUsedPct != 20 || segs[1].StartUsedPct != 5 || segs[1].EndUsedPct != 5 {
		t.Fatalf("segment deltas %+v", segs)
	}
}

func TestHistoryKeyMatching(t *testing.T) {
	cases := []struct {
		key, id string
		want    bool
	}{
		{"claude", "claude", true},
		{"claude", "cc0", true},
		{"m4p/claude", "cc0", true},
		{"claude:cc1", "cc0", false},
		{"codex", "cc0", false},
		{"m4p/codex", "co0", true},
		{"agy", "ag0", true},
		{"agy:ag2", "ag2", true},
		{"m4p/codex:co1", "co1", true},
		{"agy:ag2", "ag0", false},
		{"m4p/claude:cc1", "cc1", true},
		{"m4p/claude:cc1", "claude:cc1", true},
		{"local/claude:cc1", "cc1", true},
		{"codex", "cc1", false},
		{"m4p/codex", "codex", true},
		{"claude:cc1", "cc1", true},
	}
	for _, c := range cases {
		if got := historyKeyMatches(c.key, c.id); got != c.want {
			t.Fatalf("historyKeyMatches(%q, %q) = %v, want %v", c.key, c.id, got, c.want)
		}
	}
}

func (e *ratioEnv) flip(t *testing.T, minutes int, used func(i int) float64) int {
	t.Helper()
	before := e.rows(t)
	for i := range minutes {
		e.s.Set(LocalHost, "codex", e.read("codex", "codex-app-server", used(i), 20))
		e.now = e.now.Add(time.Minute)
	}
	return e.rows(t) - before
}

func TestPairPoolsKeepTheirOldSamplingRule(t *testing.T) {
	for _, c := range []struct {
		name    string
		minutes int
		used    func(i int) float64
		want    int
	}{
		{"lagging servers flipping for two hours", 120, func(i int) float64 { return float64(10 + i%2) }, 2},
		{"unchanged for two hours", 120, func(int) float64 { return 10 }, 1},
		{"rising every minute", 12, func(i int) float64 { return float64(10 + i) }, 12},
	} {
		if got := newRatioEnv(t).flip(t, c.minutes, c.used); got != c.want {
			t.Fatalf("%s: %d rows, want %d", c.name, got, c.want)
		}
	}
}

func TestHistorySkipsColdStartPools(t *testing.T) {
	e := newRatioEnv(t)
	for _, row := range [][2]string{{"claude:cc1", "cold:opus"}, {"claude:cc2", "cold:opus"}, {"claude:cc1", "seven_day"}} {
		if _, err := e.db.Exec(`INSERT INTO quota_samples (key, pool, plan, five_used, five_resets_at, week_used, week_resets_at, at)
			VALUES (?, ?, '', 1, '', 1, '', ?)`, row[0], row[1], stampAt(e.now)); err != nil {
			t.Fatal(err)
		}
	}
	if pools := poolsOf(t, e, "cc1"); len(pools) != 1 || len(pools["seven_day"]) != 1 {
		t.Fatalf("pools %v", pools)
	}
	h, err := e.s.History(t.Context(), "cc2", e.now.Add(-time.Hour), e.now.Add(time.Hour))
	if err != nil || len(h.Keys) != 0 || len(h.Samples) != 0 {
		t.Fatal(h, err)
	}
}
