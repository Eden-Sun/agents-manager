package quota

import (
	"strings"
	"time"
)

func LimitHitExpired(hit *LimitHit, now time.Time) bool {
	if hit == nil || hit.Until == nil {
		return false
	}
	t, ok := ParseUTC(*hit.Until)
	return ok && !now.Before(t)
}

func GrokReadingClearsHit(hit *LimitHit, fresh *Quota, now time.Time) bool {
	if fresh.Source != "grok-usage" || ReadingIsStale(fresh, false, now) {
		return false
	}
	reading, ok1 := ParseUTC(fresh.UpdatedAt)
	at, ok2 := ParseUTC(hit.At)
	if !ok1 || !ok2 || !reading.After(at) {
		return false
	}
	var w *Window
	if hit.Bucket != nil {
		switch *hit.Bucket {
		case "five_hour":
			w = fresh.FiveHour
		case "seven_day":
			w = fresh.SevenDay
		}
	}
	return w != nil && !w.Critical()
}

func AgyReadingClearsHit(hit *LimitHit, fresh *Quota, now time.Time) bool {
	if hit == nil || fresh == nil || fresh.Source != "agy-usage" || fresh.ErrorReason != nil || ReadingIsStale(fresh, false, now) {
		return false
	}
	if strings.Contains(strings.ToLower(hit.Message), "prepaid balance is insufficient") {
		return false
	}
	var w *Window
	if hit.Bucket != nil {
		switch *hit.Bucket {
		case AgyGeminiBucket:
			if fresh.ArgonWeekly != nil && fresh.ArgonWeekly.Critical() {
				return false
			}
			w = fresh.FiveHour
		case AgyGeminiWeeklyBucket:
			if fresh.ArgonWeekly != nil && fresh.ArgonWeekly.Critical() {
				return false
			}
			w = fresh.SevenDay
		case AgyClaudeGPTBucket:
			w = fresh.ClaudeGPTFiveHour
		case AgyClaudeGPTWeeklyBucket:
			w = fresh.ClaudeGPTWeekly
		}
	}
	if w == nil || w.Critical() {
		return false
	}
	stamp := fresh.UpdatedAt
	if w.ObservedAt != nil {
		stamp = *w.ObservedAt
	}
	reading, ok1 := ParseUTC(stamp)
	at, ok2 := ParseUTC(hit.At)
	return ok1 && ok2 && reading.After(at) && now.Sub(reading) <= StaleAfter
}

func bothWindowsOpenedAfter(hit *LimitHit, fresh *Quota) bool {
	at, ok := ParseUTC(hit.At)
	if !ok {
		return false
	}
	opened := func(w *Window, length time.Duration) bool {
		if w == nil || w.ResetsAt == nil {
			return false
		}
		r, ok := ParseUTC(*w.ResetsAt)
		return ok && !r.Add(-length).Before(at)
	}
	return opened(fresh.FiveHour, FiveHourLen) && opened(fresh.SevenDay, SevenDayLen)
}

func RecalibrateLimitHit(hit LimitHit, fresh *Quota) *LimitHit {
	return recalibrateLimitHitAt(hit, fresh, clock(), true)
}

func recalibrateLimitHitAt(hit LimitHit, fresh *Quota, now time.Time, grokPct bool) *LimitHit {
	keep := func() *LimitHit { h := hit; return &h }
	if hit.Bucket == nil && hit.Until == nil && CodexReadingAfterHit(&hit, fresh) {
		return keep()
	}
	if CodexReadingAfterHit(&hit, fresh) {
		var full bool
		if hit.Bucket == nil {
			full = (fresh.FiveHour != nil && fresh.FiveHour.Critical()) || (fresh.SevenDay != nil && fresh.SevenDay.Critical())
		} else {
			switch *hit.Bucket {
			case "five_hour":
				full = fresh.FiveHour != nil && fresh.FiveHour.Critical()
			case "seven_day", AgyGeminiWeeklyBucket:
				full = fresh.SevenDay != nil && fresh.SevenDay.Critical()
			case AgyGeminiBucket:
				full = fresh.FiveHour != nil && fresh.FiveHour.Critical()
			case AgyClaudeGPTBucket:
				full = fresh.ClaudeGPTFiveHour != nil && fresh.ClaudeGPTFiveHour.Critical()
			case AgyClaudeGPTWeeklyBucket:
				full = fresh.ClaudeGPTWeekly != nil && fresh.ClaudeGPTWeekly.Critical()
			default:
				full = true
			}
		}
		if !full {
			return nil
		}
	}
	if grokPct && (GrokReadingClearsHit(&hit, fresh, now) || AgyReadingClearsHit(&hit, fresh, now)) {
		return nil
	}
	if hit.Bucket == nil {
		if bothWindowsOpenedAfter(&hit, fresh) {
			return nil
		}
		return keep()
	}
	var w *Window
	var length time.Duration
	switch *hit.Bucket {
	case "five_hour", AgyGeminiBucket:
		w, length = fresh.FiveHour, 5*time.Hour
	case AgyGeminiWeeklyBucket:
		w, length = fresh.SevenDay, 7*24*time.Hour
	case AgyClaudeGPTBucket:
		w, length = fresh.ClaudeGPTFiveHour, 5*time.Hour
	case AgyClaudeGPTWeeklyBucket:
		w, length = fresh.ClaudeGPTWeekly, 7*24*time.Hour
	case "seven_day", "fable", "opus", "sonnet":
		w, length = fresh.SevenDay, 7*24*time.Hour
		if *hit.Bucket == "fable" {
			w = fresh.Fable
		}
	default:
		return keep()
	}
	if w == nil || w.ResetsAt == nil {
		return keep()
	}
	resets, ok := ParseUTC(*w.ResetsAt)
	if !ok {
		return keep()
	}
	at, ok := ParseUTC(hit.At)
	if !ok {
		return keep()
	}
	if !resets.After(at) {
		return keep()
	}
	if !resets.Add(-length).Before(at) {
		return nil
	}
	if hit.Until == nil {
		s := FormatTime(resets)
		hit.Until = &s
	} else if u, ok := ParseUTC(*hit.Until); !ok || resets.Before(u) {
		s := FormatTime(resets)
		hit.Until = &s
	}
	return keep()
}
