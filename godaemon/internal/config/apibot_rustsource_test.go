package config

import (
	"os"
	"strings"
	"testing"
)

func TestAPIBotValidationMessagesAndDefaultsMatchTheRustSource(t *testing.T) {
	rust, err := os.ReadFile("../../../crates/am-config/src/api_bot.rs")
	if err != nil {
		t.Fatal(err)
	}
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
		if !strings.Contains(string(rust), `"`+template+`"`) {
			t.Errorf("Rust no longer has %q", template)
		}
		if !strings.Contains(string(mine), `"`+strings.ReplaceAll(template, "{}", "%d")+`"`) {
			t.Errorf("Go no longer has %q", template)
		}
	}
	for _, def := range []string{
		"pub fn default_max_api_calls_per_turn() -> u32 {\n    20\n}",
		"pub fn default_max_requests_per_hour() -> u32 {\n    0\n}",
		"pub fn default_turn_timeout_secs() -> u64 {\n    1800\n}",
		"pub fn default_max_output_tokens() -> u32 {\n    8192\n}",
		"pub fn default_max_checkpoint_bytes() -> usize {\n    8_388_608\n}",
		"pub fn default_command_timeout_secs() -> u64 {\n    60\n}",
		"pub fn default_max_tool_output_bytes() -> usize {\n    65536\n}",
		"pub fn default_compact_at_input_tokens() -> u32 {\n    150_000\n}",
		"pub fn default_clear_tool_uses_at_input_tokens() -> u32 {\n    100_000\n}",
		"pub fn default_clear_tool_uses_keep() -> u32 {\n    3\n}",
		"pub fn default_clear_tool_uses_clear_at_least() -> u32 {\n    5000\n}",
	} {
		if !strings.Contains(string(rust), def) {
			t.Errorf("Rust default drifted: %q", def)
		}
	}
}
