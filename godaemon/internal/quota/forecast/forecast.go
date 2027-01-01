package forecast

import (
	"math"
	"slices"
	"time"
)

func isZeroUnstarted(s Sample, defaultLen time.Duration) bool {
	if s.Used > 0 {
		return false
	}
	return s.ResetsAt.IsZero() || isIdleSlidingSample(s, defaultLen)
}

func effectiveLatest(clean []Sample, now time.Time, defaultLen time.Duration) Sample {
	latest := clean[len(clean)-1]
	if latest.Source == "" || !isZeroUnstarted(latest, defaultLen) {
		return latest
	}
	hostAgreed := map[string]bool{latest.Source: true}
	for i := len(clean) - 2; i >= 0; i-- {
		s := clean[i]
		if s.Source == "" {
			continue
		}
		if isZeroUnstarted(s, defaultLen) {
			hostAgreed[s.Source] = true
			continue
		}
		if hostAgreed[s.Source] {
			continue
		}
		if !s.ResetsAt.IsZero() && s.ResetsAt.After(now) {
			return s
		}
	}
	return latest
}

func coveredHistoryHours(clean []Sample, now time.Time, staleAfter time.Duration) float64 {
	if len(clean) == 0 {
		return 0
	}
	var covered time.Duration
	for i := 1; i < len(clean); i++ {
		dt := clean[i].At.Sub(clean[i-1].At)
		if dt > 0 && dt <= staleAfter {
			covered += dt
		}
	}
	if tail := now.Sub(clean[len(clean)-1].At); tail > 0 && tail <= staleAfter {
		covered += tail
	}
	return covered.Hours()
}

func Evaluate(samples []Sample, now time.Time, cfg Config, limitHitActive bool) Reading {
	cfg = fillConfigDefaults(cfg)
	if now.IsZero() {
		return sanitizeReading(Reading{Verdict: VerdictUnknown, Reason: "no_clock"})
	}
	clean := sanitizeSamples(samples, now)
	if len(clean) == 0 {
		r := Reading{Verdict: VerdictUnknown, Reason: "no_samples"}
		if limitHitActive {
			r.Verdict = VerdictShort
			r.LimitHit = true
			r.Reason = "limit_hit"
		}
		return sanitizeReading(r)
	}

	latest := effectiveLatest(clean, now, cfg.Class.DefaultLen())
	age := now.Sub(latest.At)
	if age < 0 {
		age = 0
	}
	historyHours := coveredHistoryHours(clean, now, cfg.StaleAfter)

	wins := CleanWindows(clean, cfg, now)
	closedCount := 0
	for i, w := range wins {
		if !w.Closed || w.MaxUsed <= 0 {
			continue
		}
		if i+1 < len(wins) && wins[i+1].FirstAt.Before(w.ResetsAt.Add(-ResetStepJitter)) {
			continue
		}
		closedCount++
	}

	base := Reading{
		RemainingPct:  max(0.0, 100.0-latest.Used),
		SampleAge:     age,
		HistoryHours:  historyHours,
		ClosedWindows: closedCount,
		Provisional:   cfg.Class == PoolWeekly && closedCount < 2,
	}

	if limitHitActive {
		base.Verdict = VerdictShort
		base.LimitHit = true
		base.Reason = "limit_hit"
		if !latest.ResetsAt.IsZero() && latest.ResetsAt.After(now) {
			base.HoursToReset = latest.ResetsAt.Sub(now).Hours()
		}
		return sanitizeReading(base)
	}

	if age > cfg.StaleAfter {
		if latest.Used >= 98.0 && !latest.ResetsAt.IsZero() && latest.ResetsAt.After(now) {
			base.Verdict = VerdictShort
			base.Reason = "old_reading"
			base.HoursToReset = latest.ResetsAt.Sub(now).Hours()
			base.Cover = 0
			return sanitizeReading(base)
		}
		base.Verdict = VerdictUnknown
		base.Reason = "stale"
		return sanitizeReading(base)
	}

	if latest.ResetsAt.IsZero() {
		if cfg.Class == Pool5h && latest.Used == 0 {
			base.Verdict = VerdictAmple
			base.Unstarted = true
			base.Reason = "unstarted"
			base.RemainingPct = 100.0
			base.WindowLenHours = cfg.Class.DefaultLen().Hours()
			base.Cover = MaxCover
			base.SparePct = 100.0
			return sanitizeReading(base)
		}
		base.Verdict = VerdictUnknown
		base.Reason = "missing_reset"
		return sanitizeReading(base)
	}

	if cfg.Class == Pool5h && isIdleSlidingSample(latest, cfg.Class.DefaultLen()) {
		base.Verdict = VerdictAmple
		base.Unstarted = true
		base.Reason = "unstarted"
		base.RemainingPct = 100.0
		base.WindowLenHours = cfg.Class.DefaultLen().Hours()
		base.HoursToReset = latest.ResetsAt.Sub(now).Hours()
		base.Cover = MaxCover
		base.SparePct = 100.0
		return sanitizeReading(base)
	}

	var curWin *Window
	for i := len(wins) - 1; i >= 0; i-- {
		if !wins[i].Closed && isSameResetWindow(wins[i].ResetsAt, latest.ResetsAt) {
			curWin = &wins[i]
			break
		}
	}
	if curWin == nil {
		base.Verdict = VerdictUnknown
		base.Reason = "no_active_window"
		return sanitizeReading(base)
	}

	winLen := curWin.ObservedLen
	if winLen <= 0 {
		winLen = cfg.Class.DefaultLen()
	}
	base.WindowLenHours = winLen.Hours()

	tLeft := curWin.ResetsAt.Sub(now)
	if tLeft < 0 {
		tLeft = 0
	}
	base.HoursToReset = tLeft.Hours()

	elapsed := winLen - tLeft
	if elapsed < 0 {
		elapsed = 0
	}
	base.ElapsedHours = elapsed.Hours()

	curUsed := curWin.EndUsed
	base.RemainingPct = max(0.0, 100.0-curUsed)

	if base.RemainingPct < CriticalLeftPct {
		base.Verdict = VerdictShort
		base.Reason = "remaining_under_2"
		base.Cover = 0
		return sanitizeReading(base)
	}

	if !curWin.AnomalyUntil.IsZero() && now.Before(curWin.AnomalyUntil) {
		base.Verdict = VerdictUnknown
		base.Reason = "anomaly"
		return sanitizeReading(base)
	}

	avg24h := recentAvgRate(wins, now, cfg.Lookback, cfg.Class)
	base.Avg24hPerHour = avg24h

	var winAvg float64
	if elapsed >= cfg.MinElapsed {
		winAvg = curUsed / elapsed.Hours()
	} else {
		winAvg = max(preResetRate(wins, curWin, avg24h), curUsed/cfg.MinElapsed.Hours())
	}
	base.WinAvgPerHour = winAvg

	var burstRate float64
	if cfg.Class == Pool5h && (cfg.Method == MethodBurstP90 || cfg.Method == MethodBurstP75) {
		q := 0.90
		if cfg.Method == MethodBurstP75 {
			q = 0.75
		}
		burstRate = hourlyBurstQuantile(wins, now, cfg.Lookback, q, cfg.Class)
	}
	base.BurstPerHour = burstRate

	rate := max(winAvg, avg24h)
	if burstRate > rate {
		rate = burstRate
	}
	base.RatePerHour = rate

	need := rate * base.HoursToReset
	base.ProjectedNeed = need

	var cover float64
	switch {
	case base.RemainingPct <= 0:
		cover = 0
	case need <= 0:
		cover = MaxCover
	default:
		cover = min(MaxCover, base.RemainingPct/need)
	}
	base.Cover = cover

	base.SparePct = max(0.0, base.RemainingPct-need)
	if base.HoursToReset > 0 {
		base.SparePerHour = base.SparePct / max(base.HoursToReset, 0.25)
	}

	switch {
	case cover >= cfg.CoverAmple:
		base.Verdict = VerdictAmple
	case cover >= cfg.CoverWatch:
		base.Verdict = VerdictWatch
	default:
		base.Verdict = VerdictShort
		if rate > 0 {
			base.RunoutHours = base.RemainingPct / rate
		}
	}

	return sanitizeReading(base)
}

func fillConfigDefaults(cfg Config) Config {
	def := DefaultConfig(cfg.Class)
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = def.StaleAfter
	}
	if cfg.AnomalyCooldown <= 0 {
		cfg.AnomalyCooldown = def.AnomalyCooldown
	}
	if cfg.MinElapsed <= 0 {
		cfg.MinElapsed = def.MinElapsed
	}
	if cfg.Lookback <= 0 {
		cfg.Lookback = def.Lookback
	}
	if cfg.CoverAmple <= 0 {
		cfg.CoverAmple = def.CoverAmple
	}
	if cfg.CoverWatch <= 0 {
		cfg.CoverWatch = def.CoverWatch
	}
	if cfg.Method == "" {
		cfg.Method = def.Method
	}
	return cfg
}

func preResetRate(wins []Window, cur *Window, fallback float64) float64 {
	for i := len(wins) - 1; i >= 0; i-- {
		w := &wins[i]
		if w == cur || !w.Closed {
			continue
		}
		dur := w.ObservedLen
		if dur <= 0 {
			dur = w.ResetsAt.Sub(w.FirstAt)
		}
		if dur > 0 {
			return max(0.0, w.MaxUsed/dur.Hours())
		}
	}
	return fallback
}

func windowStart(w Window, class PoolClass) time.Time {
	winLen := w.ObservedLen
	if winLen <= 0 {
		winLen = class.DefaultLen()
	}
	return w.ResetsAt.Add(-winLen)
}

type resetHighWater struct {
	reset time.Time
	used  float64
}

func findResetHighWater(seen []resetHighWater, reset time.Time) int {
	for i := range seen {
		if isSameResetWindow(seen[i].reset, reset) {
			return i
		}
	}
	return -1
}

func recentAvgRate(wins []Window, now time.Time, lookback time.Duration, class PoolClass) float64 {
	since := now.Add(-lookback)
	var totalDelta float64
	var earliest time.Time
	var seen []resetHighWater

	for _, w := range wins {
		if len(w.Samples) == 0 || w.LastAt.Before(since) {
			continue
		}
		wStart := windowStart(w, class)
		beganInLookback := !wStart.Before(since)
		seenIdx := findResetHighWater(seen, w.ResetsAt)
		var prev *Sample
		for i := range w.Samples {
			s := &w.Samples[i]
			if s.At.Before(since) {
				prev = s
				continue
			}
			if earliest.IsZero() || s.At.Before(earliest) {
				earliest = s.At
			}
			var d float64
			if prev != nil {
				d = s.Used - prev.Used
			} else if s.Used > 0 && beganInLookback {
				if seenIdx >= 0 {
					d = s.Used - seen[seenIdx].used
				} else {
					d = s.Used
					if wStart.Before(earliest) {
						earliest = wStart
					}
				}
			}
			if d > 0 {
				totalDelta += d
			}
			if seenIdx >= 0 {
				if s.Used > seen[seenIdx].used {
					seen[seenIdx].used = s.Used
				}
			} else {
				seen = append(seen, resetHighWater{reset: w.ResetsAt, used: s.Used})
				seenIdx = len(seen) - 1
			}
			prev = s
		}
	}
	if earliest.IsZero() || totalDelta <= 0 {
		return 0
	}
	span := now.Sub(earliest)
	if span < time.Hour {
		span = time.Hour
	}
	if span > lookback {
		span = lookback
	}
	return totalDelta / span.Hours()
}

func hourlyBurstQuantile(wins []Window, now time.Time, lookback time.Duration, q float64, class PoolClass) float64 {
	hours := int(lookback / time.Hour)
	if hours <= 0 {
		return 0
	}
	buckets := make([]float64, hours)
	seenBucket := make([]bool, hours)
	since := now.Add(-time.Duration(hours) * time.Hour)
	var seenReset []resetHighWater

	for _, w := range wins {
		if len(w.Samples) == 0 || w.LastAt.Before(since) {
			continue
		}
		wStart := windowStart(w, class)
		beganInLookback := !wStart.Before(since)
		seenIdx := findResetHighWater(seenReset, w.ResetsAt)
		var prev *Sample
		for i := range w.Samples {
			s := &w.Samples[i]
			if s.At.Before(since) {
				prev = s
				continue
			}
			idx := int(s.At.Sub(since) / time.Hour)
			if idx >= hours {
				idx = hours - 1
			}
			if idx < 0 {
				idx = 0
			}
			seenBucket[idx] = true
			var d float64
			if prev != nil {
				d = s.Used - prev.Used
			} else if s.Used > 0 && beganInLookback {
				if seenIdx >= 0 {
					d = s.Used - seenReset[seenIdx].used
				} else {
					d = s.Used
				}
			}
			if d > 0 {
				buckets[idx] += d
			}
			if seenIdx >= 0 {
				if s.Used > seenReset[seenIdx].used {
					seenReset[seenIdx].used = s.Used
				}
			} else {
				seenReset = append(seenReset, resetHighWater{reset: w.ResetsAt, used: s.Used})
				seenIdx = len(seenReset) - 1
			}
			prev = s
		}
	}

	var rates []float64
	for i, ok := range seenBucket {
		if ok {
			rates = append(rates, buckets[i])
		}
	}
	if len(rates) < 3 {
		return 0
	}
	slices.Sort(rates)
	pos := q * float64(len(rates)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return rates[lo]
	}
	frac := pos - float64(lo)
	return rates[lo]*(1-frac) + rates[hi]*frac
}

func finite(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func sanitizeReading(r Reading) Reading {
	r.RemainingPct = finite(r.RemainingPct)
	r.HoursToReset = finite(r.HoursToReset)
	r.ElapsedHours = finite(r.ElapsedHours)
	r.WindowLenHours = finite(r.WindowLenHours)
	r.RatePerHour = finite(r.RatePerHour)
	r.WinAvgPerHour = finite(r.WinAvgPerHour)
	r.Avg24hPerHour = finite(r.Avg24hPerHour)
	r.BurstPerHour = finite(r.BurstPerHour)
	r.ProjectedNeed = finite(r.ProjectedNeed)
	r.Cover = finite(r.Cover)
	r.SparePct = finite(r.SparePct)
	r.SparePerHour = finite(r.SparePerHour)
	r.RunoutHours = finite(r.RunoutHours)
	r.HistoryHours = finite(r.HistoryHours)
	return r
}
