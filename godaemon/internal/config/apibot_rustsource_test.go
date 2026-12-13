package config

import (
	"os"
	"strings"
	"testing"
)

func TestAPIBotValidationMessagesAndDefaultsMatchTheRustSource(t *testing.T) {
	mine, err := os.ReadFile("apibot_limits.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, template := range []string{
		"max_api_calls_per_turn must be in 1..=64, got {}",
		"max_requests_per_hour must be 0 (unlimited) or in 1..=10000, got {}",
		"turn_timeout_secs must be in 1..=3600, got {}",
		"max_output_tokens must be in 1..=64000, got {}",
		"max_checkpoint_bytes must be in 1..=8388608, got {}",
		"command_timeout_secs must be in 1..=300, got {}",
		"command_timeout_secs ({}) cannot exceed turn_timeout_secs ({})",
		"max_tool_output_bytes must be in 1..=1048576, got {}",
		"compact_at_input_tokens must be 0 or in 50000..=900000, got {}",
		"clear_tool_uses_at_input_tokens must be 0 or in 20000..=900000, got {}",
		"clear_tool_uses_keep must be in 1..=50, got {}",
		"clear_tool_uses_clear_at_least must be in 1000..=100000, got {}",
		"max_turn_cost_microusd must be greater than 0",
		"max_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): {}",
		"max_turn_cost_microusd is required when api_bot is enabled",
		"auto_lower_effort_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): {}",
	} {
		if !strings.Contains(string(mine), `"`+strings.ReplaceAll(template, "{}", "%d")+`"`) {
			t.Errorf("Go no longer has %q", template)
		}
	}
	b := DefaultAPIBotCfg()
	if b.MaxAPICallsPerTurn != 20 || b.MaxRequestsPerHour != 0 || b.TurnTimeoutSecs != 1800 || b.MaxOutputTokens != 8192 ||
		b.MaxCheckpointBytes != 8_388_608 || b.CommandTimeoutSecs != 60 || b.MaxToolOutputBytes != 65536 ||
		b.CompactAtInputTokens != 150_000 || b.ClearToolUsesAtInputTokens != 100_000 || b.ClearToolUsesKeep != 3 ||
		b.ClearToolUsesClearAtLeast != 5000 {
		t.Errorf("api_bot defaults drifted: %+v", b)
	}
}
