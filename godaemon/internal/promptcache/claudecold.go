package promptcache

import "time"

type statusCall struct {
	codexCall
	requests int64
	window   string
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
	if c, ok := pairedCost(prev.codexCall, next.codexCall); ok {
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
