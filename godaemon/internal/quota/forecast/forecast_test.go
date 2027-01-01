package forecast

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, ok := quota.ParseUTC(s)
	if !ok {
		t.Fatalf("bad time %q", s)
	}
	return ts
}

func assertFiniteReading(t *testing.T, r Reading) {
	t.Helper()
	vals := []float64{
		r.RemainingPct, r.HoursToReset, r.ElapsedHours, r.WindowLenHours,
		r.RatePerHour, r.WinAvgPerHour, r.Avg24hPerHour, r.BurstPerHour,
		r.ProjectedNeed, r.Cover, r.SparePct, r.SparePerHour,
		r.RunoutHours, r.HistoryHours,
	}
	for i, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("field %d is not finite: %v (reading=%+v)", i, v, r)
		}
	}
	switch r.Verdict {
	case VerdictAmple, VerdictWatch, VerdictShort, VerdictUnknown:
	default:
		t.Fatalf("invalid verdict %q", r.Verdict)
	}
}

func TestExtractFillerAndFableWeekly(t *testing.T) {
	rows := []quota.HistorySample{
		{
			Key: "acct-alpha", Pool: "claude_gpt_five_hour",
			FiveUsed: 0, FiveResetsAt: "2026-12-28T17:52:08.785Z",
			WeekUsed: 0, WeekResetsAt: "2026-12-28T17:52:08.785Z",
			At: "2026-12-28T17:52:08.785Z",
		},
		{
			Key: "acct-beta", Pool: "fable",
			FiveUsed: 92, FiveResetsAt: "2027-01-01T06:00:00.000Z",
			WeekUsed: 0, WeekResetsAt: "2027-01-01T06:00:00.000Z",
			At: "2027-01-01T02:30:00.000Z",
		},
		{
			Key: "node-b/acct-beta", Pool: "fable",
			FiveUsed: 92, FiveResetsAt: "2027-01-01T02:35:00.000Z",
			WeekUsed: 0, WeekResetsAt: "2027-01-01T02:35:00.000Z",
			At: "2027-01-01T02:35:00.000Z",
		},
	}

	streams := ExtractHistorySamples(rows)

	cg5 := streams[LogicalClaudeGPTFiveHour]
	if cg5 == nil || len(cg5.Samples) != 1 {
		t.Fatalf("expected 1 claude_gpt_five_hour sample, got %+v", cg5)
	}
	if !cg5.Samples[0].ResetsAt.IsZero() {
		t.Fatalf("expected filler resets_at == at to become zero, got %v", cg5.Samples[0].ResetsAt)
	}
	if cg5.Class != Pool5h {
		t.Fatalf("expected Pool5h, got %v", cg5.Class)
	}

	fab := streams[LogicalFable]
	if fab == nil || len(fab.Samples) != 2 {
		t.Fatalf("expected 2 fable samples, got %+v", fab)
	}
	if fab.Class != PoolWeekly {
		t.Fatalf("expected fable to be PoolWeekly, got %v", fab.Class)
	}
	if fab.Samples[0].Used != 92 {
		t.Fatalf("expected fable used=92 from five_used, got %v", fab.Samples[0].Used)
	}
	if fab.Samples[0].ResetsAt.IsZero() {
		t.Fatalf("expected valid reset on first fable sample")
	}
	if !fab.Samples[1].ResetsAt.IsZero() {
		t.Fatalf("expected filler reset on second fable sample to become zero")
	}
	if fab.Samples[1].Source != "node-b" {
		t.Fatalf("expected remote host source node-b, got %q", fab.Samples[1].Source)
	}
}

func TestDropJumpAnomalyAndCrossHostEcho(t *testing.T) {
	reset := mustTime(t, "2026-12-27T11:37:00.000Z")
	base := mustTime(t, "2026-12-27T06:40:00.000Z")

	crossHost := []Sample{
		{At: base, Used: 19, ResetsAt: reset, Source: "local"},
		{At: base.Add(1 * time.Second), Used: 12, ResetsAt: reset.Add(-107 * time.Second), Source: "remote"},
		{At: base.Add(23 * time.Second), Used: 23, ResetsAt: reset, Source: "local"},
		{At: base.Add(60 * time.Second), Used: 22, ResetsAt: reset.Add(-107 * time.Second), Source: "remote"},
		{At: base.Add(90 * time.Second), Used: 28, ResetsAt: reset, Source: "local"},
	}
	cfg := DefaultConfig(Pool5h)
	rCross := Evaluate(crossHost, base.Add(2*time.Minute), cfg, false)
	assertFiniteReading(t, rCross)
	if rCross.Verdict == VerdictUnknown {
		t.Fatalf("cross-host lagging echo should not trigger anomaly unknown: %+v", rCross)
	}

	sameHostDrop := []Sample{
		{At: base, Used: 50, ResetsAt: reset, Source: "local"},
		{At: base.Add(5 * time.Minute), Used: 20, ResetsAt: reset, Source: "local"},
	}
	rDrop := Evaluate(sameHostDrop, base.Add(10*time.Minute), cfg, false)
	assertFiniteReading(t, rDrop)
	if rDrop.Verdict != VerdictUnknown || rDrop.Reason != "anomaly" {
		t.Fatalf("expected unknown/anomaly after same-host drop, got %+v", rDrop)
	}

	sameHostDropRecovered := append(sameHostDrop,
		Sample{At: base.Add(40 * time.Minute), Used: 22, ResetsAt: reset, Source: "local"},
	)
	rRec := Evaluate(sameHostDropRecovered, base.Add(41*time.Minute), cfg, false)
	assertFiniteReading(t, rRec)
	if rRec.Verdict == VerdictUnknown {
		t.Fatalf("expected recovery after cooldown, got %+v", rRec)
	}

	sameHostJump := []Sample{
		{At: base, Used: 10, ResetsAt: reset, Source: "local"},
		{At: base.Add(45 * time.Second), Used: 35, ResetsAt: reset, Source: "local"},
	}
	rJump := Evaluate(sameHostJump, base.Add(5*time.Minute), cfg, false)
	assertFiniteReading(t, rJump)
	if rJump.Verdict != VerdictUnknown || rJump.Reason != "anomaly" {
		t.Fatalf("expected unknown/anomaly after >20 jump, got %+v", rJump)
	}
}

func TestObservedWindowLengthAndResetJitter(t *testing.T) {
	t0 := mustTime(t, "2026-12-27T00:00:00.000Z")
	samples := []Sample{
		{At: t0.Add(10 * time.Minute), Used: 10, ResetsAt: t0.Add(24 * time.Hour)},
		{At: t0.Add(23*time.Hour + 30*time.Minute), Used: 40, ResetsAt: t0.Add(24*time.Hour + 2*time.Minute)},
		{At: t0.Add(24*time.Hour + 10*time.Minute), Used: 15, ResetsAt: t0.Add(48 * time.Hour)},
		{At: t0.Add(47*time.Hour + 30*time.Minute), Used: 30, ResetsAt: t0.Add(48*time.Hour - 90*time.Second)},
		{At: t0.Add(48*time.Hour + 10*time.Minute), Used: 10, ResetsAt: t0.Add(72 * time.Hour)},
	}
	cfg := DefaultConfig(PoolWeekly)
	wins := CleanWindows(samples, cfg, t0.Add(50*time.Hour))
	if len(wins) != 3 {
		t.Fatalf("expected 3 windows despite minute jitter, got %d", len(wins))
	}
	if wins[2].ObservedLen != 24*time.Hour {
		t.Fatalf("expected observed 24h daily window length, got %v", wins[2].ObservedLen)
	}
}

func TestMissingResetStaleAndZeroEdgeCases(t *testing.T) {
	now := mustTime(t, "2026-12-30T12:00:00.000Z")
	cfg5 := DefaultConfig(Pool5h)
	cfgW := DefaultConfig(PoolWeekly)

	rUnstarted := Evaluate([]Sample{{At: now.Add(-2 * time.Minute), Used: 0}}, now, cfg5, false)
	assertFiniteReading(t, rUnstarted)
	if rUnstarted.Verdict != VerdictAmple || !rUnstarted.Unstarted {
		t.Fatalf("expected unstarted 5h = ample, got %+v", rUnstarted)
	}

	rMissingUsed := Evaluate([]Sample{{At: now.Add(-2 * time.Minute), Used: 15}}, now, cfg5, false)
	assertFiniteReading(t, rMissingUsed)
	if rMissingUsed.Verdict != VerdictUnknown {
		t.Fatalf("expected missing reset with >0 used = unknown, got %+v", rMissingUsed)
	}

	rMissingWeek := Evaluate([]Sample{{At: now.Add(-2 * time.Minute), Used: 0}}, now, cfgW, false)
	assertFiniteReading(t, rMissingWeek)
	if rMissingWeek.Verdict != VerdictUnknown {
		t.Fatalf("expected missing reset on weekly = unknown, got %+v", rMissingWeek)
	}

	rFresh35 := Evaluate([]Sample{{At: now.Add(-35 * time.Minute), Used: 10, ResetsAt: now.Add(3 * time.Hour)}}, now, cfg5, false)
	assertFiniteReading(t, rFresh35)
	if rFresh35.Verdict == VerdictUnknown {
		t.Fatalf("expected 35m 5h reading to be fresh (<45m stale limit), got %+v", rFresh35)
	}

	rStale := Evaluate([]Sample{{At: now.Add(-46 * time.Minute), Used: 10, ResetsAt: now.Add(3 * time.Hour)}}, now, cfg5, false)
	assertFiniteReading(t, rStale)
	if rStale.Verdict != VerdictUnknown || rStale.Reason != "stale" {
		t.Fatalf("expected 46m 5h reading to be stale, got %+v", rStale)
	}

	rZeroRate := Evaluate([]Sample{
		{At: now.Add(-2 * time.Hour), Used: 0, ResetsAt: now.Add(3 * time.Hour)},
		{At: now.Add(-1 * time.Minute), Used: 0, ResetsAt: now.Add(3 * time.Hour)},
	}, now, cfg5, false)
	assertFiniteReading(t, rZeroRate)
	if rZeroRate.Verdict != VerdictAmple {
		t.Fatalf("expected zero rate = ample, got %+v", rZeroRate)
	}

	rZeroLeft := Evaluate([]Sample{
		{At: now.Add(-1 * time.Minute), Used: 100, ResetsAt: now.Add(2 * time.Hour)},
	}, now, cfg5, false)
	assertFiniteReading(t, rZeroLeft)
	if rZeroLeft.Verdict != VerdictShort {
		t.Fatalf("expected zero left = short, got %+v", rZeroLeft)
	}

	rLimitHit := Evaluate([]Sample{
		{At: now.Add(-1 * time.Minute), Used: 20, ResetsAt: now.Add(3 * time.Hour)},
	}, now, cfg5, true)
	assertFiniteReading(t, rLimitHit)
	if rLimitHit.Verdict != VerdictShort || !rLimitHit.LimitHit {
		t.Fatalf("expected limit hit = short, got %+v", rLimitHit)
	}
}

func TestJustAfterResetReusesPreResetRate(t *testing.T) {
	t0 := mustTime(t, "2026-12-28T00:00:00.000Z")
	r1 := t0.Add(5 * time.Hour)
	r2 := t0.Add(10 * time.Hour)
	samples := []Sample{
		{At: t0.Add(30 * time.Minute), Used: 5, ResetsAt: r1},
		{At: t0.Add(4*time.Hour + 30*time.Minute), Used: 25, ResetsAt: r1},
		{At: r1.Add(3 * time.Minute), Used: 4, ResetsAt: r2},
	}
	now := r1.Add(5 * time.Minute)
	cfg := DefaultConfig(Pool5h)
	r := Evaluate(samples, now, cfg, false)
	assertFiniteReading(t, r)
	if r.WinAvgPerHour > 10 {
		t.Fatalf("expected pre-reset rate (~5/h) instead of exploded 4/(5/60)=48/h, got %v", r.WinAvgPerHour)
	}
	if r.Verdict != VerdictAmple {
		t.Fatalf("expected ample with ~5/h rate and 96%% left over 4.9h, got %+v", r)
	}
}

func TestFableHandFormulaExample(t *testing.T) {
	now := mustTime(t, "2027-01-01T02:30:00.000Z")
	reset := now.Add(3*time.Hour + 30*time.Minute)
	samples := []Sample{
		{At: now.Add(-24 * time.Hour), Used: 80, ResetsAt: reset},
		{At: now.Add(-5 * time.Minute), Used: 92, ResetsAt: reset},
	}
	r := Evaluate(samples, now, DefaultConfig(PoolWeekly), false)
	assertFiniteReading(t, r)
	if r.Verdict != VerdictAmple {
		t.Fatalf("expected ample for 8%% left, 3.5h to reset, ~0.56%%/h, got %+v", r)
	}
	if !r.Provisional {
		t.Fatalf("expected provisional=true with <2 closed weekly windows")
	}
}

func TestPropertyAnyOrderOddInputFinite(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99))
	base := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	oddFloats := []float64{math.NaN(), math.Inf(1), math.Inf(-1), -50, 0, 0.001, 1.9, 2, 50, 99.5, 100, 150}
	sources := []string{"", "local", "remote-a", "remote-b"}
	methods := []Method{MethodHand, MethodBurstP90, MethodBurstP75}

	for iter := range 300 {
		n := rng.IntN(40)
		samples := make([]Sample, n)
		for i := range n {
			var at time.Time
			if rng.IntN(10) != 0 {
				at = base.Add(time.Duration(rng.IntN(72*60)-120) * time.Minute)
			}
			var rst time.Time
			switch rng.IntN(5) {
			case 0:
			case 1:
				rst = at
			case 2:
				rst = at.Add(-time.Duration(rng.IntN(120)) * time.Minute)
			default:
				rst = at.Add(time.Duration(rng.IntN(180*60)) * time.Minute)
			}
			samples[i] = Sample{
				At:       at,
				Used:     oddFloats[rng.IntN(len(oddFloats))],
				ResetsAt: rst,
				Source:   sources[rng.IntN(len(sources))],
			}
		}
		rng.Shuffle(len(samples), func(i, j int) { samples[i], samples[j] = samples[j], samples[i] })

		class := Pool5h
		if iter%2 == 1 {
			class = PoolWeekly
		}
		cfg := DefaultConfig(class)
		cfg.Method = methods[iter%len(methods)]
		var now time.Time
		if rng.IntN(20) != 0 {
			now = base.Add(time.Duration(rng.IntN(72*60)) * time.Minute)
		}
		r := Evaluate(samples, now, cfg, rng.IntN(10) == 0)
		assertFiniteReading(t, r)
	}
}

func TestFiveHourFixedLengthAndIdleSlidingExcluded(t *testing.T) {
	t0 := mustTime(t, "2026-12-27T00:00:00.000Z")
	var samples []Sample
	for h := 0; h < 8; h++ {
		at := t0.Add(time.Duration(h) * time.Hour)
		samples = append(samples, Sample{At: at, Used: 0, ResetsAt: at.Add(5 * time.Hour), Source: "local"})
	}
	winReset := t0.Add(13 * time.Hour)
	now := winReset.Add(-2*time.Hour - 24*time.Minute)
	samples = append(samples,
		Sample{At: winReset.Add(-4*time.Hour - 50*time.Minute), Used: 5, ResetsAt: winReset, Source: "local"},
		Sample{At: winReset.Add(-3*time.Hour - 50*time.Minute), Used: 20, ResetsAt: winReset, Source: "local"},
		Sample{At: winReset.Add(-3 * time.Hour), Used: 34, ResetsAt: winReset, Source: "local"},
		Sample{At: now.Add(-5 * time.Minute), Used: 42, ResetsAt: winReset, Source: "local"},
	)

	cfg := DefaultConfig(Pool5h)
	wins := CleanWindows(samples, cfg, now)
	if len(wins) != 1 {
		t.Fatalf("expected 1 active window (idle sliding excluded), got %d", len(wins))
	}
	if len(wins[0].Samples) != 4 {
		t.Fatalf("expected only 4 active samples in window, got %d", len(wins[0].Samples))
	}
	r := Evaluate(samples, now, cfg, false)
	assertFiniteReading(t, r)
	if r.WindowLenHours != 5.0 {
		t.Fatalf("expected fixed 5h window length, got %v", r.WindowLenHours)
	}
	if r.WinAvgPerHour < 15.5 || r.WinAvgPerHour > 16.8 {
		t.Fatalf("expected ~16.15%%/h rate for 42%% in 2.6h, got %v", r.WinAvgPerHour)
	}
	if r.Verdict != VerdictWatch {
		t.Fatalf("expected watch for 58%% left with 2.4h to go at ~16%%/h, got %+v", r)
	}
}

func TestMidWindowFirstReadingNotRecentBurn(t *testing.T) {
	now := mustTime(t, "2027-01-01T02:30:00.000Z")
	cfgW := DefaultConfig(PoolWeekly)

	rFable := Evaluate([]Sample{
		{At: now.Add(-5 * time.Minute), Used: 92, ResetsAt: now.Add(3*time.Hour + 30*time.Minute)},
	}, now, cfgW, false)
	assertFiniteReading(t, rFable)
	if rFable.Verdict != VerdictAmple || !rFable.Provisional {
		t.Fatalf("fixed acceptance case failed: expected ample+provisional, got %+v", rFable)
	}
	if rFable.Avg24hPerHour != 0 {
		t.Fatalf("mid-window first reading must not count as 24h burn, got avg24h=%v", rFable.Avg24hPerHour)
	}

	resetFlat := now.Add(100 * time.Hour)
	rFlat := Evaluate([]Sample{
		{At: now.Add(-6 * time.Hour), Used: 60, ResetsAt: resetFlat},
		{At: now.Add(-3 * time.Hour), Used: 60, ResetsAt: resetFlat},
		{At: now.Add(-5 * time.Minute), Used: 60, ResetsAt: resetFlat},
	}, now, cfgW, false)
	assertFiniteReading(t, rFlat)
	if rFlat.Avg24hPerHour != 0 {
		t.Fatalf("flat 60%% for 6h must have avg24h=0, got %v", rFlat.Avg24hPerHour)
	}
	if rFlat.RatePerHour >= 2.0 {
		t.Fatalf("flat 60%% for 6h must not be 10%%/h, got %v", rFlat.RatePerHour)
	}
}

func TestFallAcceptsNewLevelAfterCooldownNoEndlessRenewal(t *testing.T) {
	t0 := mustTime(t, "2026-12-28T00:00:00.000Z")
	reset := t0.Add(168 * time.Hour)
	samples := []Sample{
		{At: t0, Used: 57, ResetsAt: reset, Source: "local"},
		{At: t0.Add(30 * time.Minute), Used: 45, ResetsAt: reset, Source: "local"},
	}
	for h := 1; h <= 77; h++ {
		samples = append(samples, Sample{At: t0.Add(time.Duration(h)*time.Hour + 30*time.Minute), Used: 45, ResetsAt: reset, Source: "local"})
	}
	cfg := DefaultConfig(PoolWeekly)

	rDuring := Evaluate(samples, t0.Add(90*time.Minute), cfg, false)
	assertFiniteReading(t, rDuring)
	if rDuring.Verdict != VerdictUnknown || rDuring.Reason != "anomaly" {
		t.Fatalf("expected unknown/anomaly during cooldown, got %+v", rDuring)
	}

	rAfter := Evaluate(samples, t0.Add(77*time.Hour+35*time.Minute), cfg, false)
	assertFiniteReading(t, rAfter)
	if rAfter.Verdict == VerdictUnknown {
		t.Fatalf("expected recovery after cooldown without endless renewal, got %+v", rAfter)
	}
	if rAfter.RemainingPct != 55.0 {
		t.Fatalf("expected accepted level 45%% (55%% left), got remaining=%v", rAfter.RemainingPct)
	}
}

func TestRemainingUnder2AndLimitHitBeforeAnomaly(t *testing.T) {
	t0 := mustTime(t, "2026-12-29T10:00:00.000Z")
	reset := t0.Add(3 * time.Hour)
	samples := []Sample{
		{At: t0, Used: 19, ResetsAt: reset, Source: "local"},
		{At: t0.Add(5 * time.Minute), Used: 100, ResetsAt: reset, Source: "local"},
	}
	cfg := DefaultConfig(Pool5h)
	r := Evaluate(samples, t0.Add(6*time.Minute), cfg, false)
	assertFiniteReading(t, r)
	if r.Verdict != VerdictShort || r.Reason != "remaining_under_2" {
		t.Fatalf("19->100 in one step must be short (remaining_under_2), not anomaly unknown: %+v", r)
	}

	samplesJump := []Sample{
		{At: t0, Used: 10, ResetsAt: reset, Source: "local"},
		{At: t0.Add(5 * time.Minute), Used: 45, ResetsAt: reset, Source: "local"},
	}
	rHit := Evaluate(samplesJump, t0.Add(6*time.Minute), cfg, true)
	assertFiniteReading(t, rHit)
	if rHit.Verdict != VerdictShort || !rHit.LimitHit {
		t.Fatalf("limit_hit must override anomaly cooldown: %+v", rHit)
	}
}

func TestJustAfterResetUsesMaxPreResetOrMinElapsedRate(t *testing.T) {
	t0 := mustTime(t, "2026-12-28T00:00:00.000Z")
	r1 := t0.Add(5 * time.Hour)
	r2 := t0.Add(10 * time.Hour)
	samples := []Sample{
		{At: t0.Add(30 * time.Minute), Used: 5, ResetsAt: r1},
		{At: t0.Add(4*time.Hour + 30*time.Minute), Used: 25, ResetsAt: r1},
		{At: r1.Add(28 * time.Minute), Used: 45, ResetsAt: r2},
	}
	now := r1.Add(29 * time.Minute)
	r := Evaluate(samples, now, DefaultConfig(Pool5h), false)
	assertFiniteReading(t, r)
	if r.Verdict == VerdictAmple {
		t.Fatalf("45%% used in 29m must not be ample, got %+v", r)
	}
	if r.WinAvgPerHour < 89.0 {
		t.Fatalf("expected winAvg >= 45/0.5 = 90%%/h, got %v", r.WinAvgPerHour)
	}
}

func TestZeroNoResetHostNeverOverridesLiveHost(t *testing.T) {
	now := mustTime(t, "2026-12-30T12:00:00.000Z")
	reset := now.Add(2 * time.Hour)
	samples := []Sample{
		{At: now.Add(-3 * time.Minute), Used: 40, ResetsAt: reset, Source: "local"},
		{At: now.Add(-1 * time.Minute), Used: 0, ResetsAt: time.Time{}, Source: "remote"},
	}
	r := Evaluate(samples, now, DefaultConfig(Pool5h), false)
	assertFiniteReading(t, r)
	if r.Unstarted || r.RemainingPct != 60.0 {
		t.Fatalf("0%% no-reset from other host must not override live reading: %+v", r)
	}
}

func TestHistoryHoursMeasuresCoveredSpanNotFirstToLast(t *testing.T) {
	t0 := mustTime(t, "2026-12-27T00:00:00.000Z")
	reset := t0.Add(76 * time.Hour)
	var samples []Sample
	for m := 0; m <= 120; m += 15 {
		samples = append(samples, Sample{At: t0.Add(time.Duration(m) * time.Minute), Used: 10, ResetsAt: t0.Add(5 * time.Hour)})
	}
	t1 := t0.Add(72 * time.Hour)
	for m := 0; m <= 120; m += 15 {
		samples = append(samples, Sample{At: t1.Add(time.Duration(m) * time.Minute), Used: 20, ResetsAt: reset})
	}
	now := t1.Add(2 * time.Hour)
	r := Evaluate(samples, now, DefaultConfig(Pool5h), false)
	assertFiniteReading(t, r)
	if r.HistoryHours < 3.9 || r.HistoryHours > 4.2 {
		t.Fatalf("expected ~4h covered history (not 74h first-to-last), got %v", r.HistoryHours)
	}
}

func TestTwoHostsSlidingZeroDoesNotOverrideLiveHost(t *testing.T) {
	liveReset := mustTime(t, "2026-12-30T05:00:00.000Z")
	t1 := mustTime(t, "2026-12-30T01:21:00.000Z")
	t2 := mustTime(t, "2026-12-30T01:42:00.000Z")
	cfg := DefaultConfig(Pool5h)

	samples := []Sample{
		{At: t1, Used: 25, ResetsAt: liveReset, Source: "hostA"},
		{At: t2, Used: 0, ResetsAt: t2.Add(5 * time.Hour), Source: "hostB"},
	}
	rHold := Evaluate(samples, t2.Add(30*time.Second), cfg, false)
	assertFiniteReading(t, rHold)
	if rHold.Unstarted || rHold.RemainingPct != 75.0 {
		t.Fatalf("sliding 0%% from hostB must not override live hostA window: %+v", rHold)
	}

	bothAgreed := append(samples,
		Sample{At: t2.Add(1 * time.Minute), Used: 0, ResetsAt: t2.Add(5*time.Hour + time.Minute), Source: "hostA"},
	)
	rFresh := Evaluate(bothAgreed, t2.Add(2*time.Minute), cfg, false)
	assertFiniteReading(t, rFresh)
	if !rFresh.Unstarted || rFresh.Verdict != VerdictAmple {
		t.Fatalf("real early reset when both hosts agree must start fresh: %+v", rFresh)
	}

	onlyHost := []Sample{
		{At: t1, Used: 25, ResetsAt: liveReset, Source: "hostA"},
		{At: t2, Used: 0, ResetsAt: t2.Add(5 * time.Hour), Source: "hostA"},
	}
	rSingle := Evaluate(onlyHost, t2.Add(30*time.Second), cfg, false)
	assertFiniteReading(t, rSingle)
	if !rSingle.Unstarted || rSingle.Verdict != VerdictAmple {
		t.Fatalf("single host early reset must start fresh: %+v", rSingle)
	}
}

func TestRecentAvgRateDividesFromWindowStartAndCountsFlipOnce(t *testing.T) {
	winStart := mustTime(t, "2026-12-27T02:01:00.000Z")
	reset := winStart.Add(5 * time.Hour)
	now := reset.Add(-1 * time.Minute)
	samples := []Sample{
		{At: winStart.Add(3*time.Hour + 10*time.Minute), Used: 55.0, ResetsAt: reset, Source: "local"},
		{At: now.Add(-1 * time.Minute), Used: 69.5, ResetsAt: reset, Source: "local"},
	}
	r := Evaluate(samples, now, DefaultConfig(Pool5h), false)
	assertFiniteReading(t, r)
	if math.Abs(r.Avg24hPerHour-13.9) > 0.5 {
		t.Fatalf("expected ~13.9%%/h (69.5/5h from winStart), got %v", r.Avg24hPerHour)
	}

	flipReset := reset.Add(2 * time.Hour)
	flipped := []Sample{
		{At: winStart.Add(1 * time.Hour), Used: 30.0, ResetsAt: reset, Source: "local"},
		{At: winStart.Add(2 * time.Hour), Used: 10.0, ResetsAt: flipReset, Source: "remote"},
		{At: winStart.Add(3 * time.Hour), Used: 35.0, ResetsAt: reset, Source: "local"},
	}
	rFlip := Evaluate(flipped, winStart.Add(3*time.Hour+1*time.Minute), DefaultConfig(Pool5h), false)
	assertFiniteReading(t, rFlip)
	if rFlip.Avg24hPerHour > 16.0 {
		t.Fatalf("split window must not be double-counted, got avg24h=%v", rFlip.Avg24hPerHour)
	}
}

func TestWeeklyLengthRequiresFullShorterWindowAndTolerates12mResetShift(t *testing.T) {
	now := mustTime(t, "2027-01-01T02:30:00.000Z")
	r1 := now.Add(3*time.Hour + 30*time.Minute)
	r2 := r1.Add(12 * time.Minute)
	samples := []Sample{
		{At: now.Add(-20 * time.Minute), Used: 92, ResetsAt: r1},
		{At: now.Add(-5 * time.Minute), Used: 92, ResetsAt: r2},
	}
	r := Evaluate(samples, now, DefaultConfig(PoolWeekly), false)
	assertFiniteReading(t, r)
	if r.WindowLenHours != 168.0 {
		t.Fatalf("12m reset shift without full shorter cycle must stay 168h, got %v", r.WindowLenHours)
	}
	if r.Verdict != VerdictAmple || !r.Provisional {
		t.Fatalf("fixed 92%%/3.5h case must stay ample+provisional across 12m shift, got %+v", r)
	}
}

func TestStaleExhaustedWithResetAheadIsShortOldReading(t *testing.T) {
	now := mustTime(t, "2026-12-30T12:00:00.000Z")
	cfg := DefaultConfig(Pool5h)

	rOldExh := Evaluate([]Sample{
		{At: now.Add(-60 * time.Minute), Used: 99, ResetsAt: now.Add(2 * time.Hour)},
	}, now, cfg, false)
	assertFiniteReading(t, rOldExh)
	if rOldExh.Verdict != VerdictShort || rOldExh.Reason != "old_reading" {
		t.Fatalf("stale >=98%% with reset ahead must be short (old_reading), got %+v", rOldExh)
	}

	rOldPast := Evaluate([]Sample{
		{At: now.Add(-60 * time.Minute), Used: 99, ResetsAt: now.Add(-5 * time.Minute)},
	}, now, cfg, false)
	assertFiniteReading(t, rOldPast)
	if rOldPast.Verdict != VerdictUnknown || rOldPast.Reason != "stale" {
		t.Fatalf("stale >=98%% with reset already passed must be unknown (stale), got %+v", rOldPast)
	}

	rOldHalf := Evaluate([]Sample{
		{At: now.Add(-60 * time.Minute), Used: 50, ResetsAt: now.Add(2 * time.Hour)},
	}, now, cfg, false)
	assertFiniteReading(t, rOldHalf)
	if rOldHalf.Verdict != VerdictUnknown || rOldHalf.Reason != "stale" {
		t.Fatalf("stale <98%% must stay unknown (stale), got %+v", rOldHalf)
	}
}

func TestStaleLiveHostHeldAgainstZeroOtherHost(t *testing.T) {
	now := mustTime(t, "2026-12-28T00:05:00.000Z")
	liveReset := now.Add(3*time.Hour + 18*time.Minute)
	cfg := DefaultConfig(Pool5h)

	exh := []Sample{
		{At: now.Add(-46 * time.Minute), Used: 100, ResetsAt: liveReset, Source: "hostA"},
		{At: now.Add(-1 * time.Minute), Used: 0, ResetsAt: now.Add(5 * time.Hour), Source: "hostB"},
	}
	rExh := Evaluate(exh, now, cfg, false)
	assertFiniteReading(t, rExh)
	if rExh.Verdict != VerdictShort || rExh.Reason != "old_reading" {
		t.Fatalf("stale 100%% hostA + 0%% hostB must be short/old_reading, got %+v", rExh)
	}

	ninety := []Sample{
		{At: now.Add(-46 * time.Minute), Used: 90, ResetsAt: liveReset, Source: "hostA"},
		{At: now.Add(-1 * time.Minute), Used: 0, ResetsAt: now.Add(5 * time.Hour), Source: "hostB"},
	}
	rNinety := Evaluate(ninety, now, cfg, false)
	assertFiniteReading(t, rNinety)
	if rNinety.Verdict != VerdictUnknown || rNinety.Reason != "stale" {
		t.Fatalf("stale 90%% hostA + 0%% hostB must be unknown/stale, got %+v", rNinety)
	}
}

func TestProvisionalRequiresTwoCompleteWeeklyWindows(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cfg := DefaultConfig(PoolWeekly)

	cutSamples := []Sample{
		{At: base, Used: 20, ResetsAt: base.Add(7 * 24 * time.Hour)},
		{At: base.Add(2 * 24 * time.Hour), Used: 40, ResetsAt: base.Add(7 * 24 * time.Hour)},
		{At: base.Add(3 * 24 * time.Hour), Used: 15, ResetsAt: base.Add(10 * 24 * time.Hour)},
		{At: base.Add(5 * 24 * time.Hour), Used: 35, ResetsAt: base.Add(10 * 24 * time.Hour)},
		{At: base.Add(6 * 24 * time.Hour), Used: 10, ResetsAt: base.Add(14 * 24 * time.Hour)},
		{At: base.Add(12 * 24 * time.Hour), Used: 30, ResetsAt: base.Add(14 * 24 * time.Hour)},
		{At: base.Add(15 * 24 * time.Hour), Used: 10, ResetsAt: base.Add(21 * 24 * time.Hour)},
	}
	now := base.Add(15*24*time.Hour + 5*time.Minute)
	rCut := Evaluate(cutSamples, now, cfg, false)
	assertFiniteReading(t, rCut)
	if !rCut.Provisional || rCut.ClosedWindows != 1 {
		t.Fatalf("cut-short weekly fragments must not count toward 2 complete windows: provisional=%v closed=%d", rCut.Provisional, rCut.ClosedWindows)
	}

	completeSamples := []Sample{
		{At: base, Used: 20, ResetsAt: base.Add(7 * 24 * time.Hour)},
		{At: base.Add(6 * 24 * time.Hour), Used: 60, ResetsAt: base.Add(7 * 24 * time.Hour)},
		{At: base.Add(8 * 24 * time.Hour), Used: 25, ResetsAt: base.Add(14 * 24 * time.Hour)},
		{At: base.Add(13 * 24 * time.Hour), Used: 70, ResetsAt: base.Add(14 * 24 * time.Hour)},
		{At: base.Add(15 * 24 * time.Hour), Used: 10, ResetsAt: base.Add(21 * 24 * time.Hour)},
	}
	rComplete := Evaluate(completeSamples, now, cfg, false)
	assertFiniteReading(t, rComplete)
	if rComplete.Provisional || rComplete.ClosedWindows != 2 {
		t.Fatalf("2 complete closed weekly windows must clear provisional: provisional=%v closed=%d", rComplete.Provisional, rComplete.ClosedWindows)
	}
}
