package quota

import (
	"log/slog"
	"math"
	"time"
)

type freshness int

const (
	freshNone freshness = iota
	freshLess
	freshEqual
	freshGreater
)

func statuslineFreshness(existing, incoming *Quota, now time.Time) freshness {
	type reading struct {
		used float64
		at   time.Time
	}
	var old *reading
	if w := existing.FiveHour; w != nil {
		if at, ok := optTime(w.ResetsAt); ok {
			old = &reading{used: w.UsedPct, at: at}
		}
	}
	oldCurrent := old != nil && old.at.After(now)
	newW := incoming.FiveHour
	if newW == nil {
		if oldCurrent {
			return freshLess
		}
		return freshNone
	}
	newAt, ok := optTime(newW.ResetsAt)
	if !ok {
		return freshNone
	}
	switch {
	case old != nil && SameWindow(old.at, newAt):
		switch {
		case math.IsNaN(newW.UsedPct) || math.IsNaN(old.used):
			return freshNone
		case newW.UsedPct < old.used:
			return freshLess
		case newW.UsedPct > old.used:
			return freshGreater
		default:
			return freshEqual
		}
	case old != nil && newAt.After(old.at):
		return freshGreater
	case old != nil:
		if oldCurrent {
			return freshLess
		}
		return freshNone
	default:
		if newAt.After(now) {
			return freshGreater
		}
		return freshNone
	}
}

func optTime(s *string) (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	return ParseUTC(*s)
}

type statuslineClash struct {
	bucket, prevReset, incomingReset string
}

func guardStatuslineWindows(existing, incoming *Quota, now time.Time) *statuslineClash {
	fr := statuslineFreshness(existing, incoming, now)
	if fr == freshLess {
		reset := func(q *Quota) string {
			if q.FiveHour != nil && q.FiveHour.ResetsAt != nil {
				return *q.FiveHour.ResetsAt
			}
			return "none"
		}
		return &statuslineClash{"five_hour", reset(existing), reset(incoming)}
	}
	buckets := []struct {
		name     string
		old, new **Window
	}{
		{"five_hour", &existing.FiveHour, &incoming.FiveHour},
		{"seven_day", &existing.SevenDay, &incoming.SevenDay},
		{"fable", &existing.Fable, &incoming.Fable},
	}
	for _, b := range buckets {
		old, nw := *b.old, *b.new
		if old == nil || nw == nil {
			continue
		}
		oldAt, ok1 := optTime(old.ResetsAt)
		newAt, ok2 := optTime(nw.ResetsAt)
		if !ok1 || !ok2 {
			continue
		}
		if SameWindow(oldAt, newAt) {
			if fr != freshGreater {
				nw.UsedPct = rustMax(nw.UsedPct, old.UsedPct)
			}
		} else if oldAt.After(now) && newAt.Before(oldAt) {
			return &statuslineClash{b.name, *old.ResetsAt, *nw.ResetsAt}
		}
	}
	return nil
}

func sanitizePercentages(q *Quota, key string) {
	for _, b := range []struct {
		name string
		w    **Window
	}{{"five_hour", &q.FiveHour}, {"seven_day", &q.SevenDay}, {"fable", &q.Fable}} {
		win := *b.w
		if win == nil {
			continue
		}
		if math.IsNaN(win.UsedPct) || math.IsInf(win.UsedPct, 0) {
			slog.Warn("額度讀數的百分比不是有限數，丟掉這一桶", "key", key, "bucket", b.name)
			*b.w = nil
		} else if win.UsedPct < 0 || win.UsedPct > 100 {
			slog.Warn("額度讀數的百分比超出 0–100，夾進範圍", "key", key, "bucket", b.name)
			win.UsedPct = math.Max(0, math.Min(100, win.UsedPct))
		}
	}
}

func dropUnparseableResets(q *Quota, key string) {
	if _, ok := ParseUTC(q.UpdatedAt); !ok {
		slog.Warn("快取列的 updated_at 解不開，這筆讀數的年齡無從判斷", "key", key, "updated_at", q.UpdatedAt)
	}
	for _, p := range []struct {
		name string
		w    **Window
	}{
		{"five_hour", &q.FiveHour}, {"seven_day", &q.SevenDay}, {"fable", &q.Fable},
		{"claude_gpt_five_hour", &q.ClaudeGPTFiveHour}, {"claude_gpt_weekly", &q.ClaudeGPTWeekly},
	} {
		w := *p.w
		if w == nil {
			continue
		}
		if w.ResetsAt != nil {
			if _, ok := ParseUTC(*w.ResetsAt); !ok {
				slog.Warn("快取裡的重置時間解不開，載回來時丟掉", "key", key, "bucket", p.name, "resets_at", *w.ResetsAt)
				w.ResetsAt = nil
			}
		}
		if w.ObservedAt != nil {
			if _, ok := ParseUTC(*w.ObservedAt); !ok {
				slog.Warn("快取裡的觀測時間解不開，載回來時丟掉", "key", key, "bucket", p.name, "observed_at", *w.ObservedAt)
				w.ObservedAt = nil
			}
		}
	}
}
