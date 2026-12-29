package cacheclock

import "time"

func (c *Clock) Annotate(run map[string]any, kind string, last *LastTurn, now time.Time) {
	if run == nil {
		return
	}
	var apiTTL *int64
	if last != nil {
		apiTTL = last.CacheTTLSecs
	}
	status := stringField(run, "agent_status")
	runID := stringField(run, "id")
	if status != nil && *status == "working" && (last == nil || last.Status != "in_flight") && runID != nil && c.kw.WindowOpen(*runID) {
		idle := "idle"
		status = &idle
	}
	since := stringField(run, "agent_status_since")
	var line *string
	if runID != nil {
		line = c.StatuslineAt(*runID)
	}
	at := Derive(kind, status, since, last, line, isoAt(now))
	ttl, hasTTL := TTLSecsFor(kind, apiTTL)
	compacted := hasTTL && (status == nil || *status != "working") && CompactedSince(at, last)
	run["last_api_at"] = anyString(at)
	if hasTTL {
		run["cache_ttl_secs"] = ttl
	} else {
		run["cache_ttl_secs"] = nil
	}
	run["cache_compacted"] = compacted
	run["cache_kept_warm_at"] = nil
	run["keep_warm_skip"] = false
	run["keep_warm_replied_at"] = nil
	if last != nil {
		run["cache_kept_warm_at"] = anyString(last.KeptWarmAt)
		run["keep_warm_skip"] = last.KeepWarmSkip
		run["keep_warm_replied_at"] = anyString(last.KeepWarmRepliedAt)
	}
	c.pc.Annotate(run, kind, now, codexTTL())
	if hasTTL && (status == nil || *status != "working") && AutoCompactedWithoutLaterCall(last) {
		if pc, ok := run["prompt_cache"].(map[string]any); ok {
			pc["warm"] = false
		}
	}
}

func codexTTL() *int64 {
	v, ok := TTLSecs("codex")
	if !ok {
		return nil
	}
	return &v
}

func stringField(m map[string]any, k string) *string {
	s, ok := m[k].(string)
	if !ok {
		return nil
	}
	return &s
}

func anyString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
