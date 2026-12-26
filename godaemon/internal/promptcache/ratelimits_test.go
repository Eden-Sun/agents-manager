package promptcache

import (
	"testing"
	"time"
)

const (
	lineCodex   = `{"timestamp":"2026-12-26T01:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex","primary":{"used_percent":99.0,"window_minutes":300,"resets_at":1798266236},"secondary":{"used_percent":16.0,"window_minutes":10080,"resets_at":1798800000},"plan_type":"plus"}}}`
	linePremium = `{"timestamp":"2026-12-26T01:00:05.000Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"premium","primary":null,"secondary":null,"plan_type":"plus"}}}`
	lineEmpty   = `{"timestamp":"2026-12-26T01:00:06.000Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex","primary":null,"secondary":null}}}`
	lineWeekly  = `{"timestamp":"2026-12-26T01:01:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":7,"window_minutes":10080,"resets_at":1798800000},"secondary":null}}}`
)

func TestLastRateLimitsSkipsPremiumAndEmptyLines(t *testing.T) {
	r, ok := lastRateLimits(lineCodex + "\n" + linePremium + "\n" + lineEmpty + "\n")
	if !ok || len(r.Windows) != 2 || r.Windows[0].UsedPct != 99 || r.Windows[0].Minutes != 300 || r.Plan != "plus" {
		t.Fatal(ok, r)
	}
	if _, ok := lastRateLimits(linePremium + "\n" + lineEmpty); ok {
		t.Fatal("no reading expected")
	}
}

func TestRateLimitsAreTakenOnceAndNeverGoBackwards(t *testing.T) {
	s, _ := newStore()
	e := s.entryLocked("r")
	noteRateLimitsLocked(e, lineWeekly)
	r, ok := s.TakeRateLimits("r")
	if !ok || len(r.Windows) != 1 || r.Windows[0].Minutes != 10080 || !r.At.Equal(time.Date(2026, 12, 26, 1, 1, 0, 0, time.UTC)) {
		t.Fatal(ok, r)
	}
	noteRateLimitsLocked(e, lineCodex)
	if _, ok := s.TakeRateLimits("r"); ok {
		t.Fatal("older line counted again")
	}
}
