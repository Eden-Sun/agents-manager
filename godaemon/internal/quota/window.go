package quota

import (
	"strings"
	"time"
)

func lowThresholdForPlan(plan *string) float64 {
	if plan == nil {
		return LowRemainingPct
	}
	p := asciiLowerStr(strings.TrimSpace(*plan))
	switch {
	case strings.Contains(p, "ultra"):
		return LowRemainingPct / 10.0
	case strings.Contains(p, "max"):
		return LowRemainingPct / 5.0
	default:
		return LowRemainingPct
	}
}

func (w *Window) remainingPct() float64 {
	r := 100.0 - w.UsedPct
	if r < 0 {
		return 0
	}
	return r
}

func (w *Window) Low() bool {
	return w.remainingPct() < LowRemainingPct
}

func (w *Window) LowForPlan(plan *string) bool {
	return w.remainingPct() < lowThresholdForPlan(plan)
}

func (w *Window) Critical() bool {
	return w.remainingPct() < CriticalRemainingPct
}

func (w *Window) LowPaced(length time.Duration, now time.Time) bool {
	return w.LowPacedForPlan(length, now, nil)
}

func (w *Window) LowPacedForPlan(length time.Duration, now time.Time, plan *string) bool {
	if !w.LowForPlan(plan) {
		return false
	}
	if w.Critical() || w.ResetPassed(now) {
		return true
	}
	if w.ResetsAt == nil {
		return true
	}
	resets, ok := ParseUTC(*w.ResetsAt)
	if !ok {
		return true
	}
	left := int64(resets.Sub(now) / time.Second)
	if left < 0 {
		left = 0
	}
	if limit := int64(length / time.Second); left > limit {
		left = limit
	}
	timeLeftPct := float64(left) / float64(int64(length/time.Second)) * 100
	return w.remainingPct() < timeLeftPct
}

func (w *Window) ResetPassed(now time.Time) bool {
	if w.ResetsAt == nil {
		return false
	}
	resets, ok := ParseUTC(*w.ResetsAt)
	if !ok {
		return true
	}
	if resets.After(now) {
		return false
	}
	if w.ObservedAt == nil {
		return true
	}
	observed, ok := ParseUTC(*w.ObservedAt)
	if !ok {
		return true
	}
	return !observed.After(resets)
}

func (w *Window) ExhaustedAt(now time.Time) bool {
	return !w.ResetPassed(now) && w.Critical()
}

func (q *Quota) windowOf(b Bucket) *Window {
	switch b {
	case FiveHour:
		return q.FiveHour
	case SevenDay:
		return q.SevenDay
	case Fable:
		return q.Fable
	}
	return nil
}

func (q *Quota) readingOlderThan(w *Window, length time.Duration, now time.Time) bool {
	var observed *time.Time
	if w != nil && w.ObservedAt != nil {
		if t, ok := ParseUTC(*w.ObservedAt); ok {
			observed = &t
		}
	}
	if observed == nil {
		if t, ok := ParseUTC(q.UpdatedAt); ok {
			observed = &t
		}
	}
	if observed == nil {
		return true
	}
	return now.Sub(*observed) >= length
}

func (q *Quota) UsableWindow(b Bucket, now time.Time) *Window {
	return q.usable(q.windowOf(b), b.Len(), now)
}

func (q *Quota) UsableWeekly(w *Window, now time.Time) *Window {
	return q.usable(w, SevenDayLen, now)
}

func (q *Quota) usable(w *Window, length time.Duration, now time.Time) *Window {
	if w == nil || w.ResetsAt == nil && q.readingOlderThan(w, length, now) {
		return nil
	}
	return w
}

func (q *Quota) Exhausted(b Bucket, now time.Time) bool {
	w := q.UsableWindow(b, now)
	return w != nil && w.ExhaustedAt(now)
}

func SameWindow(a, b time.Time) bool {
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return d <= SameWindowSlack
}

func AlreadyPast(resets *string, now time.Time) bool {
	if resets == nil {
		return false
	}
	at, ok := ParseUTC(*resets)
	if !ok {
		return true
	}
	return !at.After(now)
}

func ReadingIsStale(q *Quota, flagged bool, now time.Time) bool {
	if flagged {
		return true
	}
	at, ok := ParseUTC(q.UpdatedAt)
	return !ok || now.Sub(at) > StaleAfter
}
