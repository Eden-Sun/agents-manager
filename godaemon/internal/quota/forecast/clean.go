package forecast

import (
	"math"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaratio"
)

func sanitizeSamples(samples []Sample, now time.Time) []Sample {
	out := make([]Sample, 0, len(samples))
	for _, s := range samples {
		if s.At.IsZero() || (!now.IsZero() && s.At.After(now)) {
			continue
		}
		if math.IsNaN(s.Used) || math.IsInf(s.Used, 0) {
			continue
		}
		u := min(100.0, max(0.0, s.Used))
		r := s.ResetsAt
		if !r.IsZero() && (r.Equal(s.At) || r.Before(s.At)) {
			r = time.Time{}
		}
		out = append(out, Sample{
			At:       s.At.UTC(),
			Used:     u,
			ResetsAt: r.UTC(),
			Source:   s.Source,
		})
	}
	slices.SortStableFunc(out, func(a, b Sample) int { return a.At.Compare(b.At) })
	return out
}

func isSameResetWindow(prev, cur time.Time) bool {
	if prev.IsZero() || cur.IsZero() {
		return false
	}
	if quotaratio.SameWindow(prev, cur) {
		return true
	}
	return cur.Sub(prev).Abs() <= ResetStepJitter
}

func isSlidingIdleReset(prev, cur Sample, defaultLen time.Duration) bool {
	if prev.Used > 0 || cur.Used > 0 {
		return false
	}
	if prev.ResetsAt.IsZero() || cur.ResetsAt.IsZero() {
		return false
	}
	dr := cur.ResetsAt.Sub(prev.ResetsAt)
	if dr <= 0 {
		return false
	}
	remCur := cur.ResetsAt.Sub(cur.At)
	remPrev := prev.ResetsAt.Sub(prev.At)
	tol := max(quotaratio.Slack, defaultLen/20)
	return (remCur-defaultLen).Abs() <= tol && (remPrev-defaultLen).Abs() <= tol
}

func CleanWindows(samples []Sample, cfg Config, now time.Time) []Window {
	clean := sanitizeSamples(samples, now)
	if len(clean) == 0 {
		return nil
	}
	defaultLen := cfg.Class.DefaultLen()
	cooldown := cfg.AnomalyCooldown
	if cooldown <= 0 {
		cooldown = DefaultConfig(cfg.Class).AnomalyCooldown
	}

	type winState struct {
		w             Window
		highWater     float64
		highWaterAt   time.Time
		highWaterSrc  string
		lastValidUsed float64
		lastValidSrc  string
		lastValidAt   time.Time
		prevRaw       Sample
	}

	var states []*winState
	for _, s := range clean {
		if s.ResetsAt.IsZero() {
			continue
		}
		if len(states) == 0 {
			st := &winState{
				w: Window{
					ResetsAt:  s.ResetsAt,
					FirstAt:   s.At,
					LastAt:    s.At,
					StartUsed: s.Used,
					MaxUsed:   s.Used,
					EndUsed:   s.Used,
					Samples:   []Sample{s},
				},
				highWater:     s.Used,
				highWaterAt:   s.At,
				highWaterSrc:  s.Source,
				lastValidUsed: s.Used,
				lastValidSrc:  s.Source,
				lastValidAt:   s.At,
				prevRaw:       s,
			}
			states = append(states, st)
			continue
		}

		cur := states[len(states)-1]
		sameWin := isSameResetWindow(cur.w.ResetsAt, s.ResetsAt)
		if !sameWin && isSlidingIdleReset(cur.prevRaw, s, defaultLen) {
			cur.w.ResetsAt = s.ResetsAt
			cur.w.LastAt = s.At
			cur.w.Samples = append(cur.w.Samples, s)
			cur.prevRaw = s
			continue
		}

		if !sameWin {
			st := &winState{
				w: Window{
					ResetsAt:  s.ResetsAt,
					FirstAt:   s.At,
					LastAt:    s.At,
					StartUsed: s.Used,
					MaxUsed:   s.Used,
					EndUsed:   s.Used,
					Samples:   []Sample{s},
				},
				highWater:     s.Used,
				highWaterAt:   s.At,
				highWaterSrc:  s.Source,
				lastValidUsed: s.Used,
				lastValidSrc:  s.Source,
				lastValidAt:   s.At,
				prevRaw:       s,
			}
			states = append(states, st)
			continue
		}

		cur.w.ResetsAt = s.ResetsAt
		cur.w.LastAt = s.At
		cur.prevRaw = s

		crossHostLag := s.Source != "" && cur.highWaterSrc != "" &&
			s.Source != cur.highWaterSrc &&
			s.At.Sub(cur.highWaterAt) <= HostLagSlack

		if s.Used < cur.highWater {
			drop := cur.highWater - s.Used
			if crossHostLag {
				continue
			}
			if drop > DropWobblePct {
				until := s.At.Add(cooldown)
				if until.After(cur.w.AnomalyUntil) {
					cur.w.AnomalyUntil = until
				}
			}
			cur.w.Samples = append(cur.w.Samples, Sample{
				At:       s.At,
				Used:     cur.highWater,
				ResetsAt: s.ResetsAt,
				Source:   s.Source,
			})
			continue
		}

		jump := s.Used - cur.highWater
		if jump > JumpAnomalyPct {
			until := s.At.Add(cooldown)
			if until.After(cur.w.AnomalyUntil) {
				cur.w.AnomalyUntil = until
			}
		}

		cur.highWater = s.Used
		cur.highWaterAt = s.At
		cur.highWaterSrc = s.Source
		cur.lastValidUsed = s.Used
		cur.lastValidSrc = s.Source
		cur.lastValidAt = s.At
		if s.Used > cur.w.MaxUsed {
			cur.w.MaxUsed = s.Used
		}
		cur.w.EndUsed = s.Used
		cur.w.Samples = append(cur.w.Samples, s)
	}

	out := make([]Window, len(states))
	for i, st := range states {
		w := st.w
		if !now.IsZero() && !w.ResetsAt.After(now) {
			w.Closed = true
		}
		out[i] = w
	}

	inferredLen := inferWindowLength(out, defaultLen)
	for i := range out {
		out[i].ObservedLen = inferredLen
	}
	return out
}

func inferWindowLength(wins []Window, defaultLen time.Duration) time.Duration {
	if len(wins) == 0 {
		return defaultLen
	}
	var maxSpan time.Duration
	for _, w := range wins {
		if len(w.Samples) == 0 {
			continue
		}
		if span := w.ResetsAt.Sub(w.FirstAt); span > maxSpan {
			maxSpan = span
		}
	}

	var backToBack []time.Duration
	for i := 1; i < len(wins); i++ {
		prev := wins[i-1]
		cur := wins[i]
		if cur.MaxUsed == 0 && prev.MaxUsed == 0 {
			continue
		}
		gap := cur.ResetsAt.Sub(prev.ResetsAt)
		if gap < 30*time.Minute {
			continue
		}
		if cur.FirstAt.Sub(prev.ResetsAt) <= max(2*time.Hour, gap/4) {
			backToBack = append(backToBack, gap)
		}
	}

	if len(backToBack) > 0 {
		slices.Sort(backToBack)
		q := backToBack[len(backToBack)/4]
		if q < maxSpan {
			q = maxSpan
		}
		return roundWindowLen(q)
	}
	if maxSpan > defaultLen+quotaratio.Slack {
		return roundWindowLen(maxSpan)
	}
	return defaultLen
}

func roundWindowLen(d time.Duration) time.Duration {
	if d <= 0 {
		return quota.FiveHourLen
	}
	if d < 2*time.Hour {
		return d.Round(15 * time.Minute)
	}
	return d.Round(time.Hour)
}
