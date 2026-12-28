package promptcache

import (
	"cmp"
	"log/slog"
	"time"
)

const claudeNextWithin = time.Minute

type statusCall struct {
	codexCall
	requests int64
	window   string
	before   *float64
}

func (s *Store) FeedStatusline(runID, statusJSON string, at time.Time) {
	next, ok := statusCallOf(statusJSON, at)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entryLocked(runID)
	prev := e.status
	if prev != nil && prev.requests == next.requests {
		return
	}
	e.status = &next
	if prev == nil || prev.requests+1 != next.requests || prev.window != next.window {
		return
	}
	used := prev.usedPct
	e.status.before = &used
	if prev.uncached >= coldMinUncached {
		var before any
		if prev.before != nil {
			before = *prev.before
		}
		slog.Info("claude cold call readings", "run", runID, "window", cmp.Or(prev.window, "5h"), "model", prev.model, "uncached", prev.uncached,
			"used_before", before, "used_at_cold", prev.usedPct, "used_next", next.usedPct, "gap_secs", int(next.at.Sub(prev.at).Seconds()))
	}
	if c, ok := pairedCost(prev.codexCall, next.codexCall, claudeNextWithin); ok {
		c.Window = prev.window
		e.cold = append(e.cold, c)
	}
}

func statusCallOf(statusJSON string, at time.Time) (statusCall, bool) {
	v, ok := decodeObject(statusJSON)
	if !ok {
		return statusCall{}, false
	}
	requests, hasRequests := i64Of(v, "prompt_cache", "requests")
	model, _ := strOf(v, "model", "id")
	input, hasInput := i64Of(v, "context_window", "current_usage", "input_tokens")
	written, _ := i64Of(v, "context_window", "current_usage", "cache_creation_input_tokens")
	read, _ := i64Of(v, "context_window", "current_usage", "cache_read_input_tokens")
	window, key := "", "five_hour"
	if _, ok := f64Of(v, "rate_limits", key, "used_percentage"); !ok {
		window, key = SevenDayWindow, "seven_day"
	}
	used, hasUsed := f64Of(v, "rate_limits", key, "used_percentage")
	resets, hasResets := i64Of(v, "rate_limits", key, "resets_at")
	if !hasRequests || !hasInput || !hasUsed || !hasResets {
		return statusCall{}, false
	}
	return statusCall{requests: requests, window: window, codexCall: codexCall{
		at: at, model: model, uncached: input + written, cached: read,
		usedPct: used, resetsAt: time.Unix(resets, 0).UTC(),
	}}, true
}

func ColdSubject(statusJSON string) (model string, recache int64) {
	v, ok := decodeObject(statusJSON)
	if !ok {
		return "", 0
	}
	model, _ = strOf(v, "model", "id")
	recache, _ = i64Of(v, "prompt_cache", "recache_tokens_if_cold")
	return model, recache
}
