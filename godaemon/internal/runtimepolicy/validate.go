package runtimepolicy

import (
	"encoding/json"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	ContextMin       uint32 = 200_000
	ClaudeBaseWindow uint32 = 200_000
	roleContextMax   uint32 = 1_000_000
	keepWarmMin      int64  = 5
	keepWarmMax      int64  = 59
	hotCompactMin    int64  = 5
	hotCompactMax    int64  = 119

	keepWarmRoundsMin int64 = 1
	keepWarmRoundsMax int64 = 12
)

func ContextWindow(kind string) uint32 {
	switch kinds.Harness(kind) {
	case "claude":
		return 1_000_000
	case "codex":
		return 400_000
	case "agy":
		return 1_048_576
	}
	return 0
}

func badPolicy(field, message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "bad_request", "reason": "invalid_runtime_policy", "field": field, "message": message}}
}

func parseValue(v any) (RuntimeSettings, *ports.LcError) {
	var s RuntimeSettings
	if _, ok := v.(map[string]any); !ok {
		return s, badPolicy("", "must be a JSON object")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return s, badPolicy("", err.Error())
	}
	if err := serdejson.UnmarshalStringWithOptions(string(raw), &s, serdejson.UnmarshalOptions{DenyUnknownFields: true}); err != nil {
		return RuntimeSettings{}, badPolicy("", err.Error())
	}
	if m := s.KeepWarmAfterMin; m != nil && (*m < keepWarmMin || *m > keepWarmMax) {
		return s, badPolicy("keep_warm_after_min", fmt.Sprintf("must be %d..=%d", keepWarmMin, keepWarmMax))
	}
	if m := s.HotCompactAfterMin; m != nil && (*m < hotCompactMin || *m > hotCompactMax) {
		return s, badPolicy("hot_compact_after_min", fmt.Sprintf("must be %d..=%d", hotCompactMin, hotCompactMax))
	}
	if s.KeepWarmAfterMin != nil && s.HotCompactAfterMin != nil && *s.HotCompactAfterMin <= *s.KeepWarmAfterMin {
		return s, badPolicy("hot_compact_after_min", "must be greater than keep_warm_after_min")
	}
	if p := s.HotCompactMinPct; p != nil && (*p < 0 || *p > 100) {
		return s, badPolicy("hot_compact_min_pct", "must be 0..=100")
	}
	if n := s.KeepWarmRounds; n != nil && (*n < keepWarmRoundsMin || *n > keepWarmRoundsMax) {
		return s, badPolicy("keep_warm_rounds", fmt.Sprintf("must be %d..=%d", keepWarmRoundsMin, keepWarmRoundsMax))
	}
	return s, nil
}

func withRole(e *ports.LcError, role string) *ports.LcError {
	if e.Kind == ports.LcBadValue {
		e.Body["role"] = role
	}
	return e
}

func ValidateRole(role string, v any) (RuntimeSettings, *ports.LcError) {
	s, e := parseValue(v)
	if e != nil {
		return s, withRole(e, role)
	}
	if s.KeepWarmRounds != nil {
		return s, withRole(badPolicy("keep_warm_rounds", "can only be set on a bot"), role)
	}
	if t := s.ContextTokens; t != nil && (*t < ContextMin || *t > roleContextMax) {
		return s, withRole(badPolicy("context_tokens", fmt.Sprintf("must be %d..=%d（實際套用時會夾到該 bot 的模型視窗）", ContextMin, roleContextMax)), role)
	}
	return s, nil
}

func ValidateBot(kind, model string, v any) (RuntimeSettings, *ports.LcError) {
	s, e := parseValue(v)
	if e != nil {
		return s, e
	}
	if t := s.ContextTokens; t != nil {
		window := ContextWindow(kind)
		if *t < ContextMin || *t > window {
			return s, &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{
				"error": "bad_request", "reason": "context_out_of_range", "field": "context_tokens", "min": ContextMin, "max": window, "got": *t,
			}}
		}
		if kinds.Harness(kind) == "claude" && *t > ClaudeBaseWindow && trimmedEmpty(model) {
			return s, badPolicy("context_tokens", "a claude context above 200000 needs a model")
		}
	}
	if s.KeepWarmRounds != nil && !supportsKeepWarmRounds(kind) {
		return s, badPolicy("keep_warm_rounds", "only claude and codex bots can be kept warm by rounds")
	}
	if m := s.KeepWarmAfterMin; m != nil {
		if ttl, ok := cacheclock.TTLSecs(kind); ok && *m*60 >= ttl {
			return s, badPolicy("keep_warm_after_min", fmt.Sprintf("must be shorter than the %s cache TTL (%d min)", kind, ttl/60))
		}
	}
	return s, nil
}

func trimmedEmpty(s string) bool {
	return strings.TrimSpace(s) == ""
}
