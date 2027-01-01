package runtimepolicy

import (
	"encoding/json"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestKeepWarmRoundsValidation(t *testing.T) {
	value := func(n int) map[string]any { return map[string]any{"keep_warm_rounds": json.Number(itoa(n))} }
	for _, kind := range []string{"claude", "codex"} {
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
	for _, kind := range []string{"muse-claude", "agy", "grok", "claude-api", "openai-api"} {
		if _, e := ValidateBot(kind, "", value(3)); e == nil {
			t.Fatal(kind)
		}
	}
	if s, e := ValidateBot("agy", "", map[string]any{"keep_warm_rounds": nil}); e != nil || s.KeepWarmRounds != nil {
		t.Fatal(e)
	}
}

func TestKeepWarmRoundsIsABotSettingOnly(t *testing.T) {
	_, e := ValidateRole("executor", map[string]any{"keep_warm_rounds": json.Number("3")})
	if e == nil || e.Body["field"] != "keep_warm_rounds" || e.Body["role"] != "executor" {
		t.Fatal(e)
	}
}

func TestStoredRoundsOnAKindWithoutACacheClockAreOff(t *testing.T) {
	raw := `{"keep_warm_rounds":3}`
	for kind, want := range map[string]int64{"claude": 3, "codex": 3, "muse-claude": 0} {
		if got := ManualKeepWarmRounds("parent_child", &db.Bot{Kind: kind, RuntimeOverrideJSON: &raw}); got != want {
			t.Fatal(kind, got)
		}
	}
}

func itoa(n int) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}
