package quotaratio

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

func reading(d time.Duration, five, week float64, fiveReset, weekReset time.Duration) Sample {
	return Sample{Plan: "pro", Five: five, Week: week, FiveReset: at(fiveReset), WeekReset: at(weekReset), At: at(d)}
}

func simulate(seed uint64, ratio float64, windows int, read func(float64) float64) ([]Sample, time.Time) {
	rng := rand.New(rand.NewPCG(seed, 7))
	now := t0
	var out []Sample
	week, weekReset := 30*rng.Float64(), now.Add(100*time.Hour)
	for range windows {
		five, fiveReset := 0.0, now.Add(fiveLen)
		speed := 0.5 + 3*rng.Float64()
		for ; now.Before(fiveReset); now = now.Add(5 * time.Minute) {
			if !now.Before(weekReset) {
				week, weekReset = 0, now.Add(weekLen)
			}
			if rng.Float64() < 0.6 {
				use := min(speed*rng.Float64(), 100-five, (100-week)*ratio)
				five += use
				week += use / ratio
			}
			jitter := time.Duration(rng.IntN(60)) * time.Second
			s := Sample{Plan: "pro", Five: read(five), Week: read(week), FiveReset: fiveReset.Add(jitter), WeekReset: weekReset.Add(jitter), At: now}
			if n := len(out); n == 0 || out[n-1].Five != s.Five || out[n-1].Week != s.Week {
				out = append(out, s)
			}
		}
	}
	return out, now
}

func TestTheRangeHoldsTheTrueRatioAndNarrows(t *testing.T) {
	reads := map[string]func(float64) float64{
		"round": math.Round, "cut": math.Floor, "decimals": func(v float64) float64 { return v },
	}
	for _, ratio := range []float64{6.5, 4.0} {
		for name, read := range reads {
			t.Run(fmt.Sprintf("%v %s", ratio, name), func(t *testing.T) {
				few, many, missed, total := 0.0, 0.0, 0, 0
				for seed := range uint64(60) {
					for _, windows := range []int{2, 4, 12, 40} {
						samples, now := simulate(seed, ratio, windows, read)
						r, ok := Estimate(samples, now)
						if !ok {
							if windows == 40 {
								t.Fatalf("seed %d: nothing after %d windows", seed, windows)
							}
							continue
						}
						total++
						if ratio < r.Low || ratio > r.High {
							missed++
						}
						if r.Low > r.Value || r.High < r.Value {
							t.Fatalf("seed %d: value outside its own range %+v", seed, r)
						}
						switch windows {
						case 4:
							few += r.High - r.Low
						case 40:
							many += r.High - r.Low
							if math.Abs(r.Value-ratio) > 0.05*ratio {
								t.Errorf("seed %d: %+v after 40 windows", seed, r)
							}
						}
					}
				}
				t.Logf("missed %d of %d; mean width %.3f after 4 windows, %.3f after 40", missed, total, few/60, many/60)
				if missed*200 > total {
					t.Errorf("the true ratio was outside the range %d of %d times", missed, total)
				}
				if name != "decimals" && many >= few/1.5 {
					t.Errorf("the range did not narrow: %.3f then %.3f", few/60, many/60)
				}
			})
		}
	}
}

func TestAFreshWeekStartsAtZero(t *testing.T) {
	s := reading(2*time.Hour, 23.400086, 5.850017, 5*time.Hour, 7*day)
	r, ok := Estimate([]Sample{s}, at(3*time.Hour))
	if !ok || r.Rounded().Value != 4 {
		t.Fatalf("%+v %v", r, ok)
	}
	old := reading(2*time.Hour, 55.25, 12.05, 5*time.Hour, 5*day)
	if r, ok := Estimate([]Sample{old}, at(3*time.Hour)); ok {
		t.Fatalf("one reading of an old week gave %+v", r)
	}
	more := reading(3*time.Hour, 65.25, 14.55, 5*time.Hour, 5*day)
	if r, ok := Estimate([]Sample{old, more}, at(3*time.Hour)); !ok || r.Rounded().Value != 4 {
		t.Fatalf("%+v %v", r, ok)
	}
}

func total(samples ...Sample) (five, week float64) {
	for _, g := range segments(samples) {
		five += g.last.Five - g.first.Five
		week += g.last.Week - g.first.Week
	}
	return five, week
}

func TestSegments(t *testing.T) {
	h := time.Hour
	for name, c := range map[string]struct {
		samples    []Sample
		five, week float64
	}{
		"a new 5h window": {[]Sample{reading(1*h, 10, 20, 5*h, 90*h), reading(2*h, 50, 30, 5*h, 90*h), reading(6*h, 5, 33, 10*h, 90*h), reading(7*h, 25, 38, 10*h, 90*h)}, 60, 15},
		"a new week":      {[]Sample{reading(1*h, 10, 90, 5*h, 2*h), reading(2*h, 20, 92, 5*h, 2*h), reading(3*h, 24, 1, 5*h, 170*h+12*time.Minute), reading(4*h, 44, 6, 5*h, 170*h+12*time.Minute)}, 30, 7},
		"jitter":          {[]Sample{reading(1*h, 10, 20, 5*h, 90*h), reading(2*h, 50, 30, 5*h+2*time.Minute, 90*h-3*time.Minute)}, 40, 10},
		"a real fall":     {[]Sample{reading(1*h, 10, 20, 5*h, 90*h), reading(2*h, 50, 30, 5*h, 90*h), reading(3*h, 5, 2, 5*h, 90*h), reading(4*h, 9, 3, 5*h, 90*h)}, 44, 11},
		"a wobble":        {[]Sample{reading(1*h, 10, 20, 5*h, 90*h), reading(2*h, 11, 20, 5*h, 90*h), reading(3*h, 10, 20, 5*h, 90*h), reading(4*h, 11, 20, 5*h, 90*h)}, 1, 0},
		"5h at 100":       {[]Sample{reading(1*h, 10, 20, 5*h, 90*h), reading(2*h, 90, 40, 5*h, 90*h), reading(3*h, 100, 43, 5*h, 90*h), reading(4*h, 100, 60, 5*h, 90*h), reading(5*h, 99, 61, 5*h, 90*h)}, 80, 20},
		"week at 100":     {[]Sample{reading(1*h, 10, 90, 5*h, 90*h), reading(2*h, 30, 95, 5*h, 90*h), reading(3*h, 60, 100, 5*h, 90*h), reading(4*h, 80, 100, 5*h, 90*h)}, 20, 5},
	} {
		if five, week := total(c.samples...); five != c.five || week != c.week {
			t.Errorf("%s: %v / %v, want %v / %v", name, five, week, c.five, c.week)
		}
	}
}

func TestNothingWhileTheReadingsSayTooLittle(t *testing.T) {
	h := time.Hour
	for name, s := range map[string][]Sample{
		"none":              nil,
		"one point of week": {reading(1*h, 10, 20, 5*h, 90*h), reading(2*h, 16, 21, 5*h, 90*h)},
		"little week":       {reading(1*h, 10.5, 20.5, 5*h, 90*h), reading(2*h, 12.1, 20.9, 5*h, 90*h)},
		"no 5h use":         {reading(1*h, 10, 20, 5*h, 90*h), reading(2*h, 10, 40, 5*h, 90*h)},
		"too old":           {reading(1*h, 10, 20, 5*h, 90*h), reading(2*h, 90, 40, 5*h, 90*h)},
	} {
		now := at(3 * h)
		if name == "too old" {
			now = at(20 * day)
		}
		if r, ok := Estimate(s, now); ok {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestANewPlanOrNewLimitsShowSoon(t *testing.T) {
	old, end := simulate(1, 6.5, 40, math.Round)
	next, _ := simulate(2, 4, 10, math.Round)
	shift := end.Sub(t0)
	for _, plan := range []string{"pro", "max"} {
		all := append([]Sample(nil), old...)
		for _, s := range next {
			s.Plan = plan
			s.At, s.FiveReset, s.WeekReset = s.At.Add(shift), s.FiveReset.Add(shift), s.WeekReset.Add(shift)
			all = append(all, s)
		}
		r, ok := Estimate(all, all[len(all)-1].At)
		if !ok || r.Low > 4 || r.High < 4 {
			t.Errorf("plan %s: %+v %v", plan, r, ok)
		}
	}
}
