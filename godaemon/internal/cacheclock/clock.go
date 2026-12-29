package cacheclock

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	APITTLDefaultSecs       = int64(300)
	APITTLLongSecs          = int64(3600)
	compactSkew             = 30 * time.Second
	cliTTLSecs        int64 = 3600
)

func TTLSecs(kind string) (int64, bool) {
	switch kind {
	case "claude", "agy", "codex":
		return cliTTLSecs, true
	default:
		return 0, false
	}
}

func TTLSecsFor(kind string, apiTTL *int64) (int64, bool) {
	if kind == kinds.ClaudeAPI {
		if apiTTL != nil && *apiTTL == APITTLLongSecs {
			return APITTLLongSecs, true
		}
		return APITTLDefaultSecs, true
	}
	return TTLSecs(kind)
}

func tracksActivity(kind string) bool {
	_, ok := TTLSecs(kind)
	return ok || kind == kinds.ClaudeAPI
}

type LastTurn struct {
	Status            string
	CompletedAt       *string
	KeptWarmAt        *string
	KeepWarmSkip      bool
	KeepWarmRepliedAt *string
	CompactedAt       *string
	SystemCompactedAt *string
	CacheTTLSecs      *int64
	CompactCommand    bool
}

func CompactedSince(lastAPIAt *string, last *LastTurn) bool {
	if lastAPIAt == nil || last == nil || last.CompactedAt == nil {
		return false
	}
	at, ok := rstime.ParseRFC3339(*lastAPIAt)
	if !ok {
		return false
	}
	c, ok := rstime.ParseRFC3339(*last.CompactedAt)
	if !ok {
		return false
	}
	return c.Add(compactSkew).Compare(at) >= 0
}

func AutoCompactedWithoutLaterCall(last *LastTurn) bool {
	if last == nil || last.SystemCompactedAt == nil || last.Status == "in_flight" {
		return false
	}
	s, ok := rstime.ParseRFC3339(*last.SystemCompactedAt)
	if !ok {
		return false
	}
	for _, at := range []*string{last.CompletedAt, last.KeptWarmAt} {
		if at == nil {
			continue
		}
		if t, ok := rstime.ParseRFC3339(*at); ok && t.Compare(s) > 0 {
			return false
		}
	}
	return true
}

func CompactedWithoutLaterCall(lastAPIAt *string, last *LastTurn) bool {
	return CompactedSince(lastAPIAt, last) || AutoCompactedWithoutLaterCall(last)
}

func Derive(kind string, agentStatus, statusSince *string, last *LastTurn, statusline *string, now string) *string {
	if !tracksActivity(kind) {
		return nil
	}
	if (agentStatus != nil && *agentStatus == "working") || (last != nil && last.Status == "in_flight") {
		return &now
	}
	var blockedSince *string
	if agentStatus != nil && *agentStatus == "blocked" {
		blockedSince = statusSince
	}
	var candidates []*string
	if last != nil {
		candidates = append(candidates, last.CompletedAt, last.SystemCompactedAt)
	}
	candidates = append(candidates, statusline, blockedSince)
	var best rstime.Time
	found := false
	for _, c := range candidates {
		if c == nil {
			continue
		}
		t, ok := rstime.ParseRFC3339(*c)
		if ok && (!found || t.Compare(best) > 0) {
			best = t
			found = true
		}
	}
	if !found {
		return nil
	}
	s := best.ISOMillis()
	return &s
}

func (c *Clock) ColdCost(runID string) (float64, string, bool) {
	return c.pc.ColdCost(runID)
}

func (c *Clock) ResumedCall(runID string, native, resume *string) (*time.Time, bool) {
	return c.pc.ResumedCall(runID, native, resume)
}

func (c *Clock) PromptCache() *promptcache.Store {
	return c.pc
}

func isoAt(t time.Time) string {
	return rstime.Time{Instant: t}.ISOMillis()
}
