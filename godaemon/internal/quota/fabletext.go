package quota

import (
	"regexp"
	"strconv"
	"time"
)

const fableTextCacheTTL = 10 * time.Minute

var fableTextRe = regexp.MustCompile(`(?:^|[\s|])F5(?: left |:) ?(\d{1,3})%`)

func FableUsedFromStatusText(text string) (float64, bool) {
	m := fableTextRe.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	left, err := strconv.Atoi(m[1])
	if err != nil || left > 100 {
		return 0, false
	}
	return float64(100 - left), true
}

func keepStoredFable(old, text *Window, now time.Time) bool {
	if old == nil || text == nil {
		return false
	}
	if old.ResetsAt != nil && AlreadyPast(old.ResetsAt, now) {
		return false
	}
	if text.UsedPct >= old.UsedPct {
		return false
	}
	observed, ok := optTime(old.ObservedAt)
	return ok && now.Sub(observed) < fableTextCacheTTL
}
