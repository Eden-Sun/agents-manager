package quotaratio

import (
	"cmp"
	"math"
	"slices"
	"time"
)

const (
	Slack    = 5 * time.Minute
	Prefer   = 14 * day
	Keep     = 30 * day
	day      = 24 * time.Hour
	fiveLen  = 5 * time.Hour
	weekLen  = 7 * day
	maxWidth = 0.25
	minWeek  = 1.0

	wholeError   = 1.0
	zeroBias     = 0.5
	decimalError = 0.5
	lagBias      = 0.25
	decimalShare = 0.9
	wobble       = 3.0
)

type Sample struct {
	Plan      string
	Five      float64
	FiveReset time.Time
	Week      float64
	WeekReset time.Time
	At        time.Time
}

type Ratio struct {
	Value, Low, High float64
}

func (r Ratio) Rounded() Ratio {
	const tiny = 1e-9
	return Ratio{
		Value: math.Round(r.Value*10) / 10,
		Low:   math.Floor(r.Low*10+tiny) / 10,
		High:  math.Ceil(r.High*10-tiny) / 10,
	}
}

func SameWindow(a, b time.Time) bool { return a.Sub(b).Abs() <= Slack }

func sameWindows(a, b Sample) bool {
	return SameWindow(a.FiveReset, b.FiveReset) && SameWindow(a.WeekReset, b.WeekReset)
}

func (s Sample) Repeats(old Sample) bool {
	return s.Five == old.Five && s.Week == old.Week && s.Plan == old.Plan && sameWindows(s, old)
}

func Estimate(samples []Sample, now time.Time) (Ratio, bool) {
	if r, ok := within(samples, now, Prefer); ok {
		return r, true
	}
	return within(samples, now, Keep)
}

func within(samples []Sample, now time.Time, span time.Duration) (Ratio, bool) {
	used := make([]Sample, 0, len(samples))
	for _, s := range samples {
		if !s.At.Before(now.Add(-span)) {
			used = append(used, s)
		}
	}
	if len(used) == 0 {
		return Ratio{}, false
	}
	slices.SortStableFunc(used, func(a, b Sample) int { return a.At.Compare(b.At) })
	plan := used[len(used)-1].Plan
	for i := len(used) - 1; i >= 0; i-- {
		if used[i].Plan != plan {
			used = used[i+1:]
			break
		}
	}
	best, gap := Ratio{}, 0.0
	for back := day; back < span; back += day {
		split, _ := slices.BinarySearchFunc(used, now.Add(-back), func(s Sample, at time.Time) int { return s.At.Compare(at) })
		older, okOlder := estimate(used[:split])
		recent, okRecent := estimate(used[split:])
		if apart := max(recent.Low-older.High, older.Low-recent.High); okOlder && okRecent && apart > gap {
			best, gap = recent, apart
		}
	}
	if gap > 0 {
		return best, true
	}
	return estimate(used)
}

type segment struct {
	first, last Sample
}

func segments(samples []Sample) []segment {
	var out []segment
	open, capped := false, false
	for _, s := range samples {
		if open {
			cur := &out[len(out)-1]
			if sameWindows(s, cur.first) {
				fall := max(cur.last.Five-s.Five, cur.last.Week-s.Week)
				if capped && fall <= wobble || fall > 0 && fall <= wobble {
					continue
				}
				if s.Five >= 100 || s.Week >= 100 {
					capped = true
					continue
				}
				if fall <= 0 {
					cur.last = s
					continue
				}
			}
		}
		open, capped = false, false
		if s.Five >= 100 || s.Week >= 100 {
			continue
		}
		first := s
		if start := s.WeekReset.Add(-weekLen); SameWindow(start, s.FiveReset.Add(-fiveLen)) && !s.At.Before(start.Add(-Slack)) {
			if len(out) == 0 || !SameWindow(out[len(out)-1].first.FiveReset, s.FiveReset) {
				first.Five, first.Week = 0, 0
			}
		}
		out = append(out, segment{first: first, last: s})
		open = true
	}
	return out
}

func whole(samples []Sample, of func(Sample) float64) bool {
	seen, decimal := 0, 0
	for _, s := range samples {
		v := of(s)
		if v <= 0 || v >= 100 {
			continue
		}
		seen++
		if math.Abs(v-math.Round(v)) > 1e-6 {
			decimal++
		}
	}
	return seen == 0 || float64(decimal) < decimalShare*float64(seen)
}

func largestDip(samples []Sample, of func(Sample) float64) float64 {
	dip, top := 0.0, 0.0
	for i, s := range samples {
		if i == 0 || !sameWindows(s, samples[i-1]) || top-of(s) > wobble {
			top = of(s)
			continue
		}
		dip = max(dip, top-of(s))
		top = max(top, of(s))
	}
	return dip
}

func side(samples []Sample, segs []segment, of func(Sample) float64) (sum, margin float64) {
	n, zeros := float64(len(segs)), 0.0
	for _, g := range segs {
		sum += of(g.last) - of(g.first)
		if of(g.first) == 0 {
			zeros++
		}
	}
	if whole(samples, of) {
		return sum, max(wholeError, largestDip(samples, of)) * min(n, math.Sqrt(n)+zeroBias*zeros)
	}
	return sum, max(decimalError, largestDip(samples, of)) * (math.Sqrt(n) + lagBias*n)
}

func clearest(segs []segment) []segment {
	slices.SortStableFunc(segs, func(a, b segment) int { return cmp.Compare(b.last.Five-b.first.Five, a.last.Five-a.first.Five) })
	best, count, sum := 0.0, 0, 0.0
	for i, g := range segs {
		sum += g.last.Five - g.first.Five
		if clear := sum / math.Sqrt(float64(i+1)); clear > best {
			best, count = clear, i+1
		}
	}
	return segs[:count]
}

func estimate(samples []Sample) (Ratio, bool) {
	segs := slices.DeleteFunc(segments(samples), func(g segment) bool {
		return g.last.Five == g.first.Five && g.last.Week == g.first.Week
	})
	if segs = clearest(segs); len(segs) == 0 {
		return Ratio{}, false
	}
	five, fiveOff := side(samples, segs, func(s Sample) float64 { return s.Five })
	week, weekOff := side(samples, segs, func(s Sample) float64 { return s.Week })
	if five <= 0 || week < minWeek || week <= weekOff {
		return Ratio{}, false
	}
	r := Ratio{Value: five / week, Low: max(0, five-fiveOff) / (week + weekOff), High: (five + fiveOff) / (week - weekOff)}
	if r.Low < r.Value*(1-maxWidth) || r.High > r.Value*(1+maxWidth) {
		return Ratio{}, false
	}
	return r, true
}
