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
				pc = m
			}
		}
	case "codex":
		if id, ok := run["id"].(string); ok {
			if u, ok := s.shownUsage(id, textOf(run["native_session_id"]), textOf(run["resume_session_id"])); ok {
				m := FromCodexUsage(u, codexTTL, now.UnixMilli())
				m["cold_five_hour_pct"] = nil
				if pct, ok := s.ColdFiveHourPct(id); ok {
					m["cold_five_hour_pct"] = pct
				}
				pc = m
			}
		}
	}
	run["prompt_cache"] = pc
}
