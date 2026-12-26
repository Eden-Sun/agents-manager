package quota

import (
	"math"
	"time"
)

const CodexRolloutSource = "codex-rollout"

type CodexRolloutWindow struct {
	UsedPct      float64
	Minutes      int64
	ResetsAtUnix int64
}

func QuotaFromCodexRollout(windows []CodexRolloutWindow, plan string, at time.Time, account *string) *Quota {
	stamp := FormatTime(at)
	q := &Quota{UpdatedAt: stamp, Source: CodexRolloutSource, Account: account, Host: LocalHost}
	if plan != "" {
		q.Plan = strp(plan)
	}
	for _, w := range windows {
		out := &Window{UsedPct: math.Max(0, math.Min(100, w.UsedPct)), ObservedAt: strp(stamp)}
		if w.ResetsAtUnix > 0 {
			out.ResetsAt = strp(FormatTime(time.Unix(w.ResetsAtUnix, 0)))
		}
		switch w.Minutes {
		case 300:
			q.FiveHour = out
		case 10080:
			q.SevenDay = out
		}
	}
	if q.FiveHour == nil && q.SevenDay == nil {
		return nil
	}
	return q
}

func keepNewerReadings(q *Quota, prev Quota) bool {
	at, ok := ParseUTC(q.UpdatedAt)
	if !ok {
		return false
	}
	if prev.LimitHit != nil {
		if hitAt, ok := ParseUTC(prev.LimitHit.At); ok && hitAt.After(at) {
			return false
		}
	}
	newer := false
	for _, p := range []struct {
		next *(*Window)
		old  *Window
	}{{&q.FiveHour, prev.FiveHour}, {&q.SevenDay, prev.SevenDay}} {
		if *p.next == nil {
			continue
		}
		if p.old != nil {
			if seen, ok := optTime(p.old.ObservedAt); ok && !at.After(seen) {
				*p.next = p.old.Clone()
				continue
			}
		}
		newer = true
	}
	if seen, ok := ParseUTC(prev.UpdatedAt); ok && seen.After(at) {
		q.UpdatedAt = prev.UpdatedAt
	}
	return newer
}
