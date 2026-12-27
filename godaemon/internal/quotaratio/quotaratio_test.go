package quotaratio

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

func reading(d time.Duration, five, week float64, fiveReset, weekReset time.Duration) Sample {
	return Sample{Plan: "pro", Five: five, Week: week, FiveReset: at(fiveReset), WeekReset: at(weekReset), At: at(d)}
}

type account struct {
	ratio float64
	read  func(float64) float64
	pace  func(*rand.Rand) float64
	lags  bool
}

func normalUse(rng *rand.Rand) float64 { return 0.5 + 3*rng.Float64() }

func exact(v float64) float64 { return v }

func simulate(seed uint64, ratio float64, windows int, read func(float64) float64) ([]Sample, time.Time) {
	return account{ratio: ratio, read: read, pace: normalUse}.simulate(seed, windows)
}

func (a account) simulate(seed uint64, windows int) ([]Sample, time.Time) {
	ratio, read := a.ratio, a.read
	rng := rand.New(rand.NewPCG(seed, 7))
	now := t0
	var out []Sample
	week, weekReset := 30*rng.Float64(), now.Add(100*time.Hour)
	for range windows {
		five, fiveReset := 0.0, now.Add(fiveLen)
		speed := a.pace(rng)
		oldFive, oldWeek := [2]float64{}, [2]float64{week, week}
		for ; now.Before(fiveReset); now = now.Add(5 * time.Minute) {
			if !now.Before(weekReset) {
				week, weekReset = 0, now.Add(weekLen)
			}
			if week == 0 {
				oldWeek = [2]float64{}
			}
			oldFive, oldWeek = [2]float64{five, oldFive[0]}, [2]float64{week, oldWeek[0]}
			if rng.Float64() < 0.6 {
				use := min(speed*rng.Float64(), 100-five, (100-week)*ratio)
				five += use
				week += use / ratio
			}
			seenFive, seenWeek := five, week
			if a.lags && rng.Float64() < 0.5 {
				seenFive = oldFive[rng.IntN(2)]
			}
			if a.lags && rng.Float64() < 0.5 {
				seenWeek = oldWeek[rng.IntN(2)]
			}
			jitter := time.Duration(rng.IntN(60)) * time.Second
			s := Sample{Plan: "pro", Five: read(seenFive), Week: read(seenWeek), FiveReset: fiveReset.Add(jitter), WeekReset: weekReset.Add(jitter), At: now}
			if n := len(out); n == 0 || out[n-1].Five != s.Five || out[n-1].Week != s.Week {
				out = append(out, s)
			}
		}
	}
	return out, now
}

func TestTheRangeHoldsTheTrueRatioAndNarrows(t *testing.T) {
	const seeds = 40
	for _, ratio := range []float64{13, 6.5, 4.0} {
		for name, a := range map[string]account{
			"round": {read: math.Round}, "cut": {read: math.Floor}, "decimals": {read: exact}, "lagging decimals": {read: exact, lags: true},
		} {
			t.Run(fmt.Sprintf("%v %s", ratio, name), func(t *testing.T) {
				a.ratio, a.pace = ratio, normalUse
				width, shown := map[int]float64{}, map[int]float64{}
				missed, total := 0, 0
				for seed := range uint64(seeds) {
					for _, windows := range []int{2, 4, 12, 40} {
						samples, now := a.simulate(seed, windows)
						r, ok := Estimate(samples, now)
						if !ok {
							continue
						}
						total++
						width[windows] += r.High - r.Low
						shown[windows]++
						if ratio < r.Low || ratio > r.High {
							missed++
						}
						if r.Low > r.Value || r.High < r.Value {
							t.Fatalf("seed %d: value outside its own range %+v", seed, r)
						}
						if windows == 40 && math.Abs(r.Value-ratio) > 0.08*ratio {
							t.Errorf("seed %d: %+v after 40 windows", seed, r)
						}
					}
				}
				few, many := width[4]/shown[4], width[40]/shown[40]
				t.Logf("missed %d of %d; shown %v; mean width %.2f after 4 windows, %.2f after 40", missed, total, shown, few, many)
				if shown[40] != seeds {
					t.Errorf("shown for %v of %d after 40 windows", shown[40], seeds)
				}
				if missed*100 > total {
					t.Errorf("the true ratio was outside the range %d of %d times", missed, total)
				}
				narrower := 1.5
				if a.lags {
					narrower = 1.2
				}
				if many >= few/narrower {
					t.Errorf("the range did not narrow: %.3f then %.3f", few, many)
				}
			})
		}
	}
}

func TestLaggingServersOfARealAccount(t *testing.T) {
	fiveReset, weekReset := time.Date(2026, 12, 27, 4, 39, 11, 0, time.UTC), time.Date(2027, 1, 3, 0, 44, 27, 0, time.UTC)
	var samples []Sample
	for i, v := range [][2]float64{
		{55.25, 12.05}, {58.9863657951355, 12.591695785522461}, {62.383559346199036, 14.583820104598999},
		{64.6292120218277, 14.336401224136353}, {64.9167388677597, 15.051114559173584}, {65.60254693031311, 14.722567796707153},
		{65.91674089431763, 15.051114559173584}, {65.62921404838562, 14.336401224136353}, {65.91674089431763, 15.051114559173584},
	} {
		s := Sample{Five: v[0], Week: v[1], FiveReset: fiveReset, WeekReset: weekReset, At: fiveReset.Add(time.Duration(i-70) * time.Minute)}
		samples = append(samples, s)
		if r, ok := Estimate(samples, s.At); ok && (r.Low > 4 || r.High < 4) {
			t.Errorf("after %d readings: %+v does not hold 4.0", i+1, r)
		}
	}
}

func TestAHighRatioAppearsAfterEnoughWindowsEvenWithLittleUse(t *testing.T) {
	for name, pace := range map[string]func(*rand.Rand) float64{
		"normal": normalUse,
		"light":  func(*rand.Rand) float64 { return 0.6 },
		"mostly idle": func(rng *rand.Rand) float64 {
			if rng.Float64() < 0.8 {
				return 0.1
			}
			return 2.5
		},
	} {
		for how, read := range map[string]func(float64) float64{"round": math.Round, "cut": math.Floor} {
			t.Run(name+" "+how, func(t *testing.T) {
				var first []int
				wrong, shown := 0, 0
				for seed := range uint64(6) {
					samples, end := account{ratio: 13, read: read, pace: pace}.simulate(seed, 144)
					seen := 0
					for windows := 6; windows <= 144; windows += 6 {
						now := t0.Add(time.Duration(windows) * fiveLen)
						n, _ := slices.BinarySearchFunc(samples, now, func(s Sample, at time.Time) int { return s.At.Compare(at) })
						r, ok := Estimate(samples[:n], now)
						if !ok {
							continue
						}
						if seen == 0 {
							seen = windows
						}
						shown++
						if r.Low > 13 || r.High < 13 {
							wrong++
						}
					}
					if seen == 0 {
						t.Fatalf("seed %d: hidden through %v", seed, end.Sub(t0))
					}
					first = append(first, seen)
				}
				slices.Sort(first)
				t.Logf("first shown after %d windows (median), %d at worst; true ratio outside %d of %d", first[len(first)/2], first[len(first)-1], wrong, shown)
				if wrong*100 > shown {
					t.Errorf("the true ratio was outside the range %d of %d times", wrong, shown)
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
	more := reading(3*time.Hour, 95.25, 22.05, 5*time.Hour, 5*day)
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
			now = at(40 * day)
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
