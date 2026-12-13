package promptcache

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func (s *Store) Annotate(run map[string]any, kind string, now time.Time, codexTTL *int64) {
	if run == nil {
		return
	}
	if (kind == "claude" || kind == kinds.MuseClaude) {
		if raw, ok := run["status_json"].(string); ok {
			if masked, ok := MaskInvalidatedContext(raw); ok {
				run["status_json"] = masked
			}
		}
	}
	var pc any
	switch kind {
	case "claude":
		if raw, ok := run["status_json"].(string); ok {
			if m := FromStatusline(raw); m != nil {
				pc = m
			}
		}
	case "codex":
		if id, ok := run["id"].(string); ok {
			if u, ok := s.usage(id); ok {
				pc = FromCodexUsage(u, codexTTL, now.UnixMilli())
			}
		}
	}
	run["prompt_cache"] = pc
}
