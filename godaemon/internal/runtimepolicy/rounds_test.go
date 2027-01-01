package runtimepolicy

import (
	"encoding/json"
	"testing"
)

func TestKeepWarmRoundsValidation(t *testing.T) {
	value := func(n int) map[string]any { return map[string]any{"keep_warm_rounds": json.Number(itoa(n))} }
	for _, kind := range []string{"claude", "codex", "muse-claude"} {
		for _, n := range []int{1, 12} {
			s, e := ValidateBot(kind, "", value(n))
			if e != nil || s.KeepWarmRounds == nil || *s.KeepWarmRounds != int64(n) {
				t.Fatal(kind, n, e)
			}
		}
	}
	for _, n := range []int{-1, 0, 13} {
		if _, e := ValidateBot("claude", "", value(n)); e == nil {
			t.Fatal(n)
		}
		if _, e := ValidateRole("executor", value(n)); e == nil {
			t.Fatal(n)
		}
	}
	for _, kind := range []string{"agy", "grok", "claude-api", "openai-api"} {
		if _, e := ValidateBot(kind, "", value(3)); e == nil {
			t.Fatal(kind)
		}
	}
	if s, e := ValidateBot("agy", "", map[string]any{"keep_warm_rounds": nil}); e != nil || s.KeepWarmRounds != nil {
		t.Fatal(e)
	}
}

func itoa(n int) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}
