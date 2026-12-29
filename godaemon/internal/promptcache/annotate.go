package promptcache

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func (s *Store) Annotate(run map[string]any, kind string, now time.Time, codexTTL *int64) {
	if run == nil {
		return
	}
	if kinds.Harness(kind) == "claude" {
		if raw, ok := run["status_json"].(string); ok {
			if masked, ok := MaskInvalidatedContext(raw); ok {
				run["status_json"] = masked
			}
		}
	}
	if kinds.Harness(kind) == "claude" {
		var rc any
		if raw, ok := run["status_json"].(string); ok {
			if m := ResumeCacheOf(raw); m != nil {
				rc = m
			}
		}
		run["resume_cache"] = rc
	}
	var pc any
	switch kinds.Harness(kind) {
	case "claude":
		if raw, ok := run["status_json"].(string); ok {
			if m := FromStatusline(raw); m != nil {
				id, _ := run["id"].(string)
				s.annotateCold(m, id)
				if cold, warm, ok := s.coldUSD(raw); ok {
					m["cold_usd"], m["warm_usd"] = cold, warm
				}
				pc = m
			}
		}
	case "codex":
		if id, ok := run["id"].(string); ok {
			if u, ok := s.shownUsage(id, textOf(run["native_session_id"]), textOf(run["resume_session_id"])); ok {
				m := FromCodexUsage(u, codexTTL, now.UnixMilli())
				s.annotateCold(m, id)
				if cold, warm, ok := s.codexColdUSD(id, u.Input); ok {
					m["cold_usd"], m["warm_usd"] = cold, warm
				}
				pc = m
			}
		}
	}
	run["prompt_cache"] = pc
}

func (s *Store) annotateCold(m map[string]any, runID string) {
	m["cold_five_hour_pct"], m["cold_seven_day_pct"] = nil, nil
	pct, window, ok := s.ColdCost(runID)
	switch {
	case !ok:
	case window == SevenDayWindow:
		m["cold_seven_day_pct"] = pct
	default:
		m["cold_five_hour_pct"] = pct
	}
}
