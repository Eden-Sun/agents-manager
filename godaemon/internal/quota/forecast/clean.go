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

func isIdleSlidingSample(s Sample, defaultLen time.Duration) bool {
	if s.Used > 0 || s.ResetsAt.IsZero() {
		return false
	}
	rem := s.ResetsAt.Sub(s.At)
	return rem >= defaultLen-quotaratio.Slack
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
		w            Window
		highWater    float64
		highWaterAt  time.Time
		highWaterSrc string
	}

	var states []*winState
	for _, s := range clean {
		if s.ResetsAt.IsZero() {
			continue
		}
		if len(states) == 0 {
			if isIdleSlidingSample(s, defaultLen) {
				continue
			}
			states = append(states, &winState{
				w: Window{
					ResetsAt:  s.ResetsAt,
					FirstAt:   s.At,
					LastAt:    s.At,
					StartUsed: s.Used,
					MaxUsed:   s.Used,
					EndUsed:   s.Used,
					Samples:   []Sample{s},
				},
				highWater:    s.Used,
				highWaterAt:  s.At,
				highWaterSrc: s.Source,
			})
			continue
		}

		cur := states[len(states)-1]
		sameWin := isSameResetWindow(cur.w.ResetsAt, s.ResetsAt)
		if !sameWin {
			if isIdleSlidingSample(s, defaultLen) {
				continue
			}
			states = append(states, &winState{
				w: Window{
					ResetsAt:  s.ResetsAt,
					FirstAt:   s.At,
					LastAt:    s.At,
					StartUsed: s.Used,
					MaxUsed:   s.Used,
					EndUsed:   s.Used,
					Samples:   []Sample{s},
				},
				highWater:    s.Used,
				highWaterAt:  s.At,
				highWaterSrc: s.Source,
			})
			continue
		}

		cur.w.ResetsAt = s.ResetsAt
		cur.w.LastAt = s.At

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
				cur.highWater = s.Used
				cur.highWaterAt = s.At
				cur.highWaterSrc = s.Source
				cur.w.EndUsed = s.Used
				cur.w.Samples = append(cur.w.Samples, s)
				continue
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

	inferredLen := inferWindowLength(out, cfg.Class)
	for i := range out {
		out[i].ObservedLen = inferredLen
	}
	return out
}

func inferWindowLength(wins []Window, class PoolClass) time.Duration {
	if class == Pool5h {
		return quota.FiveHourLen
	}
	defaultLen := quota.SevenDayLen
	var maxRem time.Duration
	for _, w := range wins {
		for _, s := range w.Samples {
			if s.ResetsAt.IsZero() {
				continue
			}
			if rem := s.ResetsAt.Sub(s.At); rem > maxRem {
				maxRem = rem
			}
		}
	}
	if maxRem <= 0 {
		return defaultLen
	}
	if maxRem > defaultLen {
		return roundWindowLen(maxRem)
	}
	if hasFullShorterWindow(wins, defaultLen) {
		return roundWindowLen(maxRem)
	}
	return defaultLen
}

func hasFullShorterWindow(wins []Window, defaultLen time.Duration) bool {
	for i := 1; i < len(wins); i++ {
		prev := wins[i-1]
		w := wins[i]
		if !w.Closed || len(w.Samples) == 0 {
			continue
		}
		cycle := w.ResetsAt.Sub(prev.ResetsAt)
		if cycle < 12*time.Hour || cycle >= defaultLen-2*time.Hour {
			continue
		}
		startedAfterPrev := !w.FirstAt.Before(prev.ResetsAt.Add(-ResetStepJitter)) && w.FirstAt.Sub(prev.ResetsAt) <= 2*time.Hour
		observedToReset := w.ResetsAt.Sub(w.LastAt) <= 2*time.Hour
		if startedAfterPrev && observedToReset {
			return true
		}
	}
	return false
}

func roundWindowLen(d time.Duration) time.Duration {
	if d <= 0 {
		return quota.FiveHourLen
	}
	if d < 2*time.Hour {
		return max(time.Hour, d.Round(15*time.Minute))
	}
	return d.Round(time.Hour)
}
