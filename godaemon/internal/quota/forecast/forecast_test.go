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
		Sample{At: base.Add(40 * time.Minute), Used: 52, ResetsAt: reset, Source: "local"},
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
		{At: t0.Add(1 * time.Hour), Used: 10, ResetsAt: t0.Add(24 * time.Hour)},
		{At: t0.Add(12 * time.Hour), Used: 40, ResetsAt: t0.Add(24*time.Hour + 2*time.Minute)},
		{At: t0.Add(25 * time.Hour), Used: 15, ResetsAt: t0.Add(48 * time.Hour)},
		{At: t0.Add(36 * time.Hour), Used: 30, ResetsAt: t0.Add(48*time.Hour - 90*time.Second)},
		{At: t0.Add(49 * time.Hour), Used: 10, ResetsAt: t0.Add(72 * time.Hour)},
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

	rStale := Evaluate([]Sample{{At: now.Add(-45 * time.Minute), Used: 10, ResetsAt: now.Add(3 * time.Hour)}}, now, cfg5, false)
	assertFiniteReading(t, rStale)
	if rStale.Verdict != VerdictUnknown || rStale.Reason != "stale" {
		t.Fatalf("expected stale = unknown, got %+v", rStale)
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
