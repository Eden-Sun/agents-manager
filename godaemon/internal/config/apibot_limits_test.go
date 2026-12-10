package config

import (
	"math"
	"reflect"
	"testing"
)

func u64(v uint64) *uint64 { return &v }

func enabledAPIBot(cost uint64) APIBotCfg {
	c := DefaultAPIBotCfg()
	c.Enabled = true
	c.MaxTurnCostMicrousd = u64(cost)
	return c
}

func TestAPIBotDefaultValues(t *testing.T) {
	d := DefaultAPIBotCfg()
	want := APIBotCfg{MaxAPICallsPerTurn: 20, MaxRequestsPerHour: 0, TurnTimeoutSecs: 1800, MaxOutputTokens: 8192, MaxCheckpointBytes: 8_388_608,
		CommandTimeoutSecs: 60, MaxToolOutputBytes: 65536, CompactAtInputTokens: 150_000, ClearToolUsesAtInputTokens: 100_000,
		ClearToolUsesKeep: 3, ClearToolUsesClearAtLeast: 5000}
	if !reflect.DeepEqual(d, want) {
		t.Fatalf("default = %+v", d)
	}
	if got := DefaultConfig().ClaudeAPI.APIBot; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultConfig api_bot = %+v", got)
	}
}

func TestAPIBotParsingFromTOMLMissingFieldsFillsDefaults(t *testing.T) {
	cfg, err := Parse([]byte("\n[claude_api]\nenabled = true\n[claude_api.api_bot]\nenabled = true\nmax_turn_cost_microusd = 500000\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := enabledAPIBot(500000)
	if !cfg.ClaudeAPI.Enabled || !reflect.DeepEqual(cfg.ClaudeAPI.APIBot, want) {
		t.Fatalf("parsed = %+v", cfg.ClaudeAPI)
	}
}

func TestAPIBotValidatedDisabledReturnsNil(t *testing.T) {
	c := DefaultAPIBotCfg()
	c.MaxTurnCostMicrousd = u64(100)
	for _, global := range []bool{false, true} {
		if l, err := c.Validated(global); l != nil || err != nil {
			t.Fatalf("disabled global=%v: %v %v", global, l, err)
		}
	}
	c.Enabled = true
	if l, err := c.Validated(false); l != nil || err != nil {
		t.Fatalf("global off: %v %v", l, err)
	}
}

func TestAPIBotValidatedBudgetValidation(t *testing.T) {
	c := DefaultAPIBotCfg()
	c.Enabled = true
	bad := func(v *uint64, msg string) {
		t.Helper()
		c.MaxTurnCostMicrousd = v
		if _, err := c.Validated(true); err == nil || err.Error() != msg {
			t.Fatalf("want %q, got %v", msg, err)
		}
	}
	good := func(v uint64, want int64) {
		t.Helper()
		c.MaxTurnCostMicrousd = u64(v)
		l, err := c.Validated(true)
		if err != nil || l == nil || l.MaxTurnCostMicrousd != want {
			t.Fatalf("cost %d: %+v %v", v, l, err)
		}
	}
	bad(nil, "max_turn_cost_microusd is required when api_bot is enabled")
	bad(u64(0), "max_turn_cost_microusd must be greater than 0")
	good(1, 1)
	good(math.MaxInt64, math.MaxInt64)
	bad(u64(math.MaxInt64+1), "max_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): 9223372036854775808")
	bad(u64(math.MaxUint64), "max_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): 18446744073709551615")
}

func TestAPIBotValidatedLimitsMappingAndBoundaries(t *testing.T) {
	c := enabledAPIBot(1000)
	l, err := c.Validated(true)
	if err != nil {
		t.Fatal(err)
	}
	want := APIBotLimits{MaxAPICallsPerTurn: 20, TurnTimeoutSecs: 1800, MaxOutputTokens: 8192, MaxCheckpointBytes: 8_388_608, CommandTimeoutSecs: 60,
		MaxToolOutputBytes: 65536, MaxTurnCostMicrousd: 1000, CompactAtInputTokens: 150_000, ClearToolUsesAtInputTokens: 100_000,
		ClearToolUsesKeep: 3, ClearToolUsesClearAtLeast: 5000}
	if !reflect.DeepEqual(*l, want) {
		t.Fatalf("limits = %+v", *l)
	}
	cases := []struct {
		name string
		edit func(*APIBotCfg)
		err  string
	}{
		{"calls 0", func(c *APIBotCfg) { c.MaxAPICallsPerTurn = 0 }, "max_api_calls_per_turn must be in 1..=64, got 0"},
		{"calls 1", func(c *APIBotCfg) { c.MaxAPICallsPerTurn = 1 }, ""},
		{"calls 64", func(c *APIBotCfg) { c.MaxAPICallsPerTurn = 64 }, ""},
		{"calls 65", func(c *APIBotCfg) { c.MaxAPICallsPerTurn = 65 }, "max_api_calls_per_turn must be in 1..=64, got 65"},
		{"rph 0", func(c *APIBotCfg) { c.MaxRequestsPerHour = 0 }, ""},
		{"rph 1", func(c *APIBotCfg) { c.MaxRequestsPerHour = 1 }, ""},
		{"rph 10000", func(c *APIBotCfg) { c.MaxRequestsPerHour = 10000 }, ""},
		{"rph 10001", func(c *APIBotCfg) { c.MaxRequestsPerHour = 10001 }, "max_requests_per_hour must be 0 (unlimited) or in 1..=10000, got 10001"},
		{"turn 0", func(c *APIBotCfg) { c.TurnTimeoutSecs = 0 }, "turn_timeout_secs must be in 1..=3600, got 0"},
		{"turn 1", func(c *APIBotCfg) { c.TurnTimeoutSecs, c.CommandTimeoutSecs = 1, 1 }, ""},
		{"turn 3600", func(c *APIBotCfg) { c.TurnTimeoutSecs, c.CommandTimeoutSecs = 3600, 300 }, ""},
		{"turn 3601", func(c *APIBotCfg) { c.TurnTimeoutSecs = 3601 }, "turn_timeout_secs must be in 1..=3600, got 3601"},
		{"cmd 0", func(c *APIBotCfg) { c.CommandTimeoutSecs = 0 }, "command_timeout_secs must be in 1..=300, got 0"},
		{"cmd 1", func(c *APIBotCfg) { c.CommandTimeoutSecs = 1 }, ""},
		{"cmd 300", func(c *APIBotCfg) { c.TurnTimeoutSecs, c.CommandTimeoutSecs = 300, 300 }, ""},
		{"cmd 301", func(c *APIBotCfg) { c.CommandTimeoutSecs = 301 }, "command_timeout_secs must be in 1..=300, got 301"},
		{"cmd over turn", func(c *APIBotCfg) { c.TurnTimeoutSecs, c.CommandTimeoutSecs = 100, 300 }, "command_timeout_secs (300) cannot exceed turn_timeout_secs (100)"},
		{"out 0", func(c *APIBotCfg) { c.MaxOutputTokens = 0 }, "max_output_tokens must be in 1..=64000, got 0"},
		{"out 1", func(c *APIBotCfg) { c.MaxOutputTokens = 1 }, ""},
		{"out 64000", func(c *APIBotCfg) { c.MaxOutputTokens = 64000 }, ""},
		{"out 64001", func(c *APIBotCfg) { c.MaxOutputTokens = 64001 }, "max_output_tokens must be in 1..=64000, got 64001"},
		{"ckpt 0", func(c *APIBotCfg) { c.MaxCheckpointBytes = 0 }, "max_checkpoint_bytes must be in 1..=8388608, got 0"},
		{"ckpt 1", func(c *APIBotCfg) { c.MaxCheckpointBytes = 1 }, ""},
		{"ckpt max", func(c *APIBotCfg) { c.MaxCheckpointBytes = 8_388_608 }, ""},
		{"ckpt over", func(c *APIBotCfg) { c.MaxCheckpointBytes = 8_388_609 }, "max_checkpoint_bytes must be in 1..=8388608, got 8388609"},
		{"tool 0", func(c *APIBotCfg) { c.MaxToolOutputBytes = 0 }, "max_tool_output_bytes must be in 1..=1048576, got 0"},
		{"tool 1", func(c *APIBotCfg) { c.MaxToolOutputBytes = 1 }, ""},
		{"tool max", func(c *APIBotCfg) { c.MaxToolOutputBytes = 1_048_576 }, ""},
		{"tool over", func(c *APIBotCfg) { c.MaxToolOutputBytes = 1_048_577 }, "max_tool_output_bytes must be in 1..=1048576, got 1048577"},
		{"compact 0", func(c *APIBotCfg) { c.CompactAtInputTokens = 0 }, ""},
		{"compact 49999", func(c *APIBotCfg) { c.CompactAtInputTokens = 49_999 }, "compact_at_input_tokens must be 0 or in 50000..=900000, got 49999"},
		{"compact 50000", func(c *APIBotCfg) { c.CompactAtInputTokens = 50_000 }, ""},
		{"compact 900000", func(c *APIBotCfg) { c.CompactAtInputTokens = 900_000 }, ""},
		{"compact 900001", func(c *APIBotCfg) { c.CompactAtInputTokens = 900_001 }, "compact_at_input_tokens must be 0 or in 50000..=900000, got 900001"},
		{"clear 0", func(c *APIBotCfg) { c.ClearToolUsesAtInputTokens = 0 }, ""},
		{"clear 19999", func(c *APIBotCfg) { c.ClearToolUsesAtInputTokens = 19_999 }, "clear_tool_uses_at_input_tokens must be 0 or in 20000..=900000, got 19999"},
		{"clear 20000", func(c *APIBotCfg) { c.ClearToolUsesAtInputTokens = 20_000 }, ""},
		{"clear 900000", func(c *APIBotCfg) { c.ClearToolUsesAtInputTokens = 900_000 }, ""},
		{"clear 900001", func(c *APIBotCfg) { c.ClearToolUsesAtInputTokens = 900_001 }, "clear_tool_uses_at_input_tokens must be 0 or in 20000..=900000, got 900001"},
		{"keep 0", func(c *APIBotCfg) { c.ClearToolUsesKeep = 0 }, "clear_tool_uses_keep must be in 1..=50, got 0"},
		{"keep 51", func(c *APIBotCfg) { c.ClearToolUsesKeep = 51 }, "clear_tool_uses_keep must be in 1..=50, got 51"},
		{"least 999", func(c *APIBotCfg) { c.ClearToolUsesClearAtLeast = 999 }, "clear_tool_uses_clear_at_least must be in 1000..=100000, got 999"},
		{"least 100001", func(c *APIBotCfg) { c.ClearToolUsesClearAtLeast = 100_001 }, "clear_tool_uses_clear_at_least must be in 1000..=100000, got 100001"},
		{"lower over", func(c *APIBotCfg) { c.AutoLowerEffortTurnCostMicrousd = u64(math.MaxInt64 + 1) }, "auto_lower_effort_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): 9223372036854775808"},
	}
	for _, tc := range cases {
		c := enabledAPIBot(1000)
		tc.edit(&c)
		_, err := c.Validated(true)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != tc.err {
			t.Errorf("%s: err = %q, want %q", tc.name, got, tc.err)
		}
	}
	c.AutoLowerEffortTurnCostMicrousd = u64(0)
	if l, err := c.Validated(true); err != nil || l.AutoLowerEffortTurnCostMicrousd != nil {
		t.Fatalf("auto lower 0: %+v %v", l, err)
	}
	c.AutoLowerEffortTurnCostMicrousd = u64(500_000)
	if l, err := c.Validated(true); err != nil || l.AutoLowerEffortTurnCostMicrousd == nil || *l.AutoLowerEffortTurnCostMicrousd != 500_000 {
		t.Fatalf("auto lower 500000: %+v %v", l, err)
	}
}

func TestAPIBotFractionalOrNegativeMoneyIsNotAnIntegerBudget(t *testing.T) {
	for _, v := range []string{"0.25", "-1"} {
		if _, err := Parse([]byte("[claude_api.api_bot]\nenabled=true\nmax_turn_cost_microusd=" + v + "\n")); err == nil {
			t.Fatalf("%s parsed", v)
		}
	}
}

func TestAPIBotTotalCapFieldsAndDefaults(t *testing.T) {
	cfg, err := Parse([]byte("[claude_api.api_bot]\nenabled=true\ntotal_cap_usd=25.5\ntotal_cap_since=\"2026-11-02T00:00:00Z\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.ClaudeAPI.APIBot
	if b.TotalCapUSD == nil || *b.TotalCapUSD != 25.5 || b.TotalCapSince == nil || *b.TotalCapSince != "2026-11-02T00:00:00Z" {
		t.Fatalf("caps = %+v", b)
	}
	cfg, err = Parse([]byte("[claude_api.api_bot]\nenabled=true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if b := cfg.ClaudeAPI.APIBot; b.TotalCapUSD != nil || b.TotalCapSince != nil {
		t.Fatalf("default caps = %+v", b)
	}
}

func TestOpenAIAPIBotDefaultsAndOptionalTurnCap(t *testing.T) {
	d := DefaultConfig().OpenAIAPI
	if d.Enabled || d.KeyFile != "~/.config/agents-manager/openai-api-key" || !reflect.DeepEqual(d.APIBot, DefaultOpenAIAPIBotCfg()) {
		t.Fatalf("default openai_api = %+v", d)
	}
	if l, err := d.APIBot.Validated(false); l != nil || err != nil {
		t.Fatalf("disabled: %v %v", l, err)
	}
	l, err := d.APIBot.Validated(true)
	if err != nil || l == nil || l.MaxTurnCostMicrousd != math.MaxInt64 || l.MaxOutputTokens != 8192 || l.CommandTimeoutSecs != 60 || l.MaxToolOutputBytes != 65536 {
		t.Fatalf("no cap: %+v %v", l, err)
	}
	cfg, err := Parse([]byte("[openai_api]\nenabled=true\nkey_file=\"/k\"\n[openai_api.api_bot]\nmax_turn_cost_microusd=7\nmax_output_tokens=100\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OpenAIAPI.Enabled || cfg.OpenAIAPI.KeyFile != "/k" {
		t.Fatalf("openai_api = %+v", cfg.OpenAIAPI)
	}
	l, err = cfg.OpenAIAPI.APIBot.Validated(cfg.OpenAIAPI.Enabled)
	if err != nil || l.MaxTurnCostMicrousd != 7 || l.MaxOutputTokens != 100 || l.TurnTimeoutSecs != 1800 {
		t.Fatalf("with cap: %+v %v", l, err)
	}
	zero := cfg.OpenAIAPI.APIBot
	zero.MaxTurnCostMicrousd = u64(0)
	if _, err := zero.Validated(true); err == nil {
		t.Fatal("0 is not unlimited")
	}
	bad := cfg.OpenAIAPI.APIBot
	bad.MaxOutputTokens = 64001
	if _, err := bad.Validated(true); err == nil {
		t.Fatal("shared bounds apply")
	}
}
