package cacheclock

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
)

const (
	APITTLDefaultSecs       = int64(300)
	APITTLLongSecs          = int64(3600)
	compactSkew             = 30 * time.Second
	claudeAgyTTLSecs  int64 = 3600
)

func TTLSecs(kind string) (int64, bool) {
	switch kind {
	case "claude", "agy":
		return claudeAgyTTLSecs, true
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

func NeverCools(kind string) bool {
	return kind == "codex"
}

func tracksActivity(kind string) bool {
	_, ok := TTLSecs(kind)
	return ok || NeverCools(kind) || kind == kinds.ClaudeAPI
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
}

func CompactedSince(lastAPIAt *string, last *LastTurn) bool {
	if lastAPIAt == nil || last == nil || last.CompactedAt == nil {
		return false
	}
	at, ok := parseTS(*lastAPIAt)
	if !ok {
		return false
	}
	c, ok := parseTS(*last.CompactedAt)
	if !ok {
		return false
	}
	return !c.Add(compactSkew).Before(at)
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
	var best time.Time
	found := false
	for _, c := range candidates {
		if c == nil {
			continue
		}
		t, ok := parseTS(*c)
		if ok && (!found || t.After(best)) {
			best = t
			found = true
		}
	}
	if !found {
		return nil
	}
	s := isoAt(best)
	return &s
}

func parseTS(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func isoAt(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func (c *Clock) PromptCache() *promptcache.Store {
	return c.pc
}
