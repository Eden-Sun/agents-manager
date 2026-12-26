package promptcache

import (
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const codexLimitID = "codex"

type RateWindow struct {
	UsedPct      float64
	Minutes      int64
	ResetsAtUnix int64
}

type RateLimits struct {
	At      time.Time
	Plan    string
	Windows []RateWindow
}

func parseRateLimits(line string) (RateLimits, bool) {
	if !strings.Contains(line, `"rate_limits"`) {
		return RateLimits{}, false
	}
	v, ok := decodeObject(line)
	if !ok {
		return RateLimits{}, false
	}
	if typ, _ := strOf(v, "type"); typ != "event_msg" {
		return RateLimits{}, false
	}
	if typ, _ := strOf(v, "payload", "type"); typ != "token_count" {
		return RateLimits{}, false
	}
	rl, ok := at(v, "payload", "rate_limits")
	if !ok {
		return RateLimits{}, false
	}
	if id, _ := strOf(rl, "limit_id"); id != codexLimitID {
		return RateLimits{}, false
	}
	ts, _ := strOf(v, "timestamp")
	t, ok := rstime.ParseRFC3339(ts)
	if !ok {
		return RateLimits{}, false
	}
	out := RateLimits{At: t.Instant}
	out.Plan, _ = strOf(rl, "plan_type")
	for _, name := range []string{"primary", "secondary"} {
		used, usedOK := f64Of(rl, name, "used_percent")
		minutes, minutesOK := i64Of(rl, name, "window_minutes")
		if !usedOK || !minutesOK {
			continue
		}
		resets, _ := i64Of(rl, name, "resets_at")
		out.Windows = append(out.Windows, RateWindow{UsedPct: used, Minutes: minutes, ResetsAtUnix: resets})
	}
	return out, len(out.Windows) > 0
}

func lastRateLimits(text string) (RateLimits, bool) {
	for end := len(text); end > 0; {
		start := strings.LastIndexByte(text[:end], '\n') + 1
		if r, ok := parseRateLimits(strings.TrimSuffix(text[start:end], "\r")); ok {
			return r, true
		}
		end = start - 1
	}
	return RateLimits{}, false
}

func noteRateLimitsLocked(e *entry, text string) {
	if r, ok := lastRateLimits(text); ok && (e.limits == nil || r.At.After(e.limits.At)) {
		e.limits = &r
	}
}

func (s *Store) TakeRateLimits(runID string) (RateLimits, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil || e.limits == nil || e.limitsTaken.Equal(e.limits.At) {
		return RateLimits{}, false
	}
	e.limitsTaken = e.limits.At
	return *e.limits, true
}
