package quota

import (
	"testing"
	"time"
)

func rolloutAt(at time.Time, five, week float64) *Quota {
	return QuotaFromCodexRollout([]CodexRolloutWindow{{UsedPct: five, Minutes: 300, ResetsAtUnix: at.Add(time.Hour).Unix()}, {UsedPct: week, Minutes: 10080}}, "plus", at, nil)
}

func TestCodexRolloutNeverOverwritesANewerReadingOrHit(t *testing.T) {
	now := time.Now().UTC()
	server := func() Quota {
		return Quota{FiveHour: &Window{UsedPct: 75, ObservedAt: sp(stampAt(now))}, UpdatedAt: stampAt(now), Source: "codex-app-server"}
	}
	q := *rolloutAt(now.Add(-time.Minute), 10, 16)
	q.SevenDay = nil
	check(t, !keepNewerReadings(&q, server()), "older line rejected")
	q = *rolloutAt(now.Add(-time.Minute), 10, 16)
	check(t, keepNewerReadings(&q, server()), "a window never seen is still taken")
	equal(t, q.FiveHour.UsedPct, 75.0, "newer five hour kept")
	q = *rolloutAt(now.Add(time.Minute), 99, 16)
	check(t, keepNewerReadings(&q, server()), "newer line taken")
	equal(t, q.FiveHour.UsedPct, 99.0, "five hour")
	hit := server()
	hit.LimitHit = &LimitHit{At: stampAt(now.Add(2 * time.Minute))}
	q = *rolloutAt(now.Add(time.Minute), 99, 16)
	check(t, !keepNewerReadings(&q, hit), "line older than the hit rejected")
	check(t, !CodexReadingAfterHit(hit.LimitHit, rolloutAt(now.Add(time.Hour), 1, 1)), "rollout does not lift a bare hit")
}

func TestCodexRolloutMapsByWindowLength(t *testing.T) {
	q := QuotaFromCodexRollout([]CodexRolloutWindow{{UsedPct: 7, Minutes: 10080}}, "", time.Now(), nil)
	check(t, q != nil && q.FiveHour == nil && q.SevenDay.UsedPct == 7, "weekly only")
	check(t, QuotaFromCodexRollout([]CodexRolloutWindow{{UsedPct: 7, Minutes: 60}}, "", time.Now(), nil) == nil, "unknown window")
}
