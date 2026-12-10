package config

import (
	"fmt"
	"math"

	"github.com/BurntSushi/toml"
)

type APIBotCfg struct {
	Enabled                         bool     `toml:"enabled"`
	MaxAPICallsPerTurn              uint32   `toml:"max_api_calls_per_turn"`
	MaxRequestsPerHour              uint32   `toml:"max_requests_per_hour"`
	TurnTimeoutSecs                 uint64   `toml:"turn_timeout_secs"`
	MaxOutputTokens                 uint32   `toml:"max_output_tokens"`
	MaxCheckpointBytes              uint64   `toml:"max_checkpoint_bytes"`
	CommandTimeoutSecs              uint64   `toml:"command_timeout_secs"`
	MaxToolOutputBytes              uint64   `toml:"max_tool_output_bytes"`
	CompactAtInputTokens            uint32   `toml:"compact_at_input_tokens"`
	ClearToolUsesAtInputTokens      uint32   `toml:"clear_tool_uses_at_input_tokens"`
	ClearToolUsesKeep               uint32   `toml:"clear_tool_uses_keep"`
	ClearToolUsesClearAtLeast       uint32   `toml:"clear_tool_uses_clear_at_least"`
	MaxTurnCostMicrousd             *uint64  `toml:"max_turn_cost_microusd"`
	AutoLowerEffortTurnCostMicrousd *uint64  `toml:"auto_lower_effort_turn_cost_microusd"`
	TotalCapUSD                     *float64 `toml:"total_cap_usd"`
	TotalCapSince                   *string  `toml:"total_cap_since"`
}

const (
	defaultMaxAPICallsPerTurn         = 20
	defaultMaxRequestsPerHour         = 0
	defaultTurnTimeoutSecs            = 1800
	defaultMaxOutputTokens            = 8192
	defaultMaxCheckpointBytes         = 8_388_608
	defaultCommandTimeoutSecs         = 60
	defaultMaxToolOutputBytes         = 65536
	defaultCompactAtInputTokens       = 150_000
	defaultClearToolUsesAtInputTokens = 100_000
	defaultClearToolUsesKeep          = 3
	defaultClearToolUsesClearAtLeast  = 5000
)

func DefaultAPIBotCfg() APIBotCfg {
	return APIBotCfg{
		MaxAPICallsPerTurn:         defaultMaxAPICallsPerTurn,
		MaxRequestsPerHour:         defaultMaxRequestsPerHour,
		TurnTimeoutSecs:            defaultTurnTimeoutSecs,
		MaxOutputTokens:            defaultMaxOutputTokens,
		MaxCheckpointBytes:         defaultMaxCheckpointBytes,
		CommandTimeoutSecs:         defaultCommandTimeoutSecs,
		MaxToolOutputBytes:         defaultMaxToolOutputBytes,
		CompactAtInputTokens:       defaultCompactAtInputTokens,
		ClearToolUsesAtInputTokens: defaultClearToolUsesAtInputTokens,
		ClearToolUsesKeep:          defaultClearToolUsesKeep,
		ClearToolUsesClearAtLeast:  defaultClearToolUsesClearAtLeast,
	}
}

type APIBotLimits struct {
	MaxAPICallsPerTurn              uint32
	MaxRequestsPerHour              uint32
	TurnTimeoutSecs                 uint64
	MaxOutputTokens                 uint32
	MaxCheckpointBytes              uint64
	CommandTimeoutSecs              uint64
	MaxToolOutputBytes              uint64
	MaxTurnCostMicrousd             int64
	CompactAtInputTokens            uint32
	ClearToolUsesAtInputTokens      uint32
	ClearToolUsesKeep               uint32
	ClearToolUsesClearAtLeast       uint32
	AutoLowerEffortTurnCostMicrousd *int64
}

func (c APIBotCfg) Validated(globalEnabled bool) (*APIBotLimits, error) {
	if !globalEnabled || !c.Enabled {
		return nil, nil
	}
	if c.MaxAPICallsPerTurn < 1 || c.MaxAPICallsPerTurn > 64 {
		return nil, fmt.Errorf("max_api_calls_per_turn must be in 1..=64, got %d", c.MaxAPICallsPerTurn)
	}
	if c.MaxRequestsPerHour > 10000 {
		return nil, fmt.Errorf("max_requests_per_hour must be 0 (unlimited) or in 1..=10000, got %d", c.MaxRequestsPerHour)
	}
	if c.TurnTimeoutSecs < 1 || c.TurnTimeoutSecs > 3600 {
		return nil, fmt.Errorf("turn_timeout_secs must be in 1..=3600, got %d", c.TurnTimeoutSecs)
	}
	if c.MaxOutputTokens < 1 || c.MaxOutputTokens > 64000 {
		return nil, fmt.Errorf("max_output_tokens must be in 1..=64000, got %d", c.MaxOutputTokens)
	}
	if c.MaxCheckpointBytes < 1 || c.MaxCheckpointBytes > 8_388_608 {
		return nil, fmt.Errorf("max_checkpoint_bytes must be in 1..=8388608, got %d", c.MaxCheckpointBytes)
	}
	if c.CommandTimeoutSecs < 1 || c.CommandTimeoutSecs > 300 {
		return nil, fmt.Errorf("command_timeout_secs must be in 1..=300, got %d", c.CommandTimeoutSecs)
	}
	if c.CommandTimeoutSecs > c.TurnTimeoutSecs {
		return nil, fmt.Errorf("command_timeout_secs (%d) cannot exceed turn_timeout_secs (%d)", c.CommandTimeoutSecs, c.TurnTimeoutSecs)
	}
	if c.MaxToolOutputBytes < 1 || c.MaxToolOutputBytes > 1_048_576 {
		return nil, fmt.Errorf("max_tool_output_bytes must be in 1..=1048576, got %d", c.MaxToolOutputBytes)
	}
	if c.CompactAtInputTokens != 0 && (c.CompactAtInputTokens < 50_000 || c.CompactAtInputTokens > 900_000) {
		return nil, fmt.Errorf("compact_at_input_tokens must be 0 or in 50000..=900000, got %d", c.CompactAtInputTokens)
	}
	if c.ClearToolUsesAtInputTokens != 0 && (c.ClearToolUsesAtInputTokens < 20_000 || c.ClearToolUsesAtInputTokens > 900_000) {
		return nil, fmt.Errorf("clear_tool_uses_at_input_tokens must be 0 or in 20000..=900000, got %d", c.ClearToolUsesAtInputTokens)
	}
	if c.ClearToolUsesKeep < 1 || c.ClearToolUsesKeep > 50 {
		return nil, fmt.Errorf("clear_tool_uses_keep must be in 1..=50, got %d", c.ClearToolUsesKeep)
	}
	if c.ClearToolUsesClearAtLeast < 1000 || c.ClearToolUsesClearAtLeast > 100_000 {
		return nil, fmt.Errorf("clear_tool_uses_clear_at_least must be in 1000..=100000, got %d", c.ClearToolUsesClearAtLeast)
	}
	var cost int64
	switch {
	case c.MaxTurnCostMicrousd == nil:
		return nil, fmt.Errorf("max_turn_cost_microusd is required when api_bot is enabled")
	case *c.MaxTurnCostMicrousd == 0:
		return nil, fmt.Errorf("max_turn_cost_microusd must be greater than 0")
	case *c.MaxTurnCostMicrousd > math.MaxInt64:
		return nil, fmt.Errorf("max_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): %d", *c.MaxTurnCostMicrousd)
	default:
		cost = int64(*c.MaxTurnCostMicrousd)
	}
	var lower *int64
	if v := c.AutoLowerEffortTurnCostMicrousd; v != nil && *v != 0 {
		if *v > math.MaxInt64 {
			return nil, fmt.Errorf("auto_lower_effort_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): %d", *v)
		}
		n := int64(*v)
		lower = &n
	}
	return &APIBotLimits{
		MaxAPICallsPerTurn:              c.MaxAPICallsPerTurn,
		MaxRequestsPerHour:              c.MaxRequestsPerHour,
		TurnTimeoutSecs:                 c.TurnTimeoutSecs,
		MaxOutputTokens:                 c.MaxOutputTokens,
		MaxCheckpointBytes:              c.MaxCheckpointBytes,
		CommandTimeoutSecs:              c.CommandTimeoutSecs,
		MaxToolOutputBytes:              c.MaxToolOutputBytes,
		MaxTurnCostMicrousd:             cost,
		CompactAtInputTokens:            c.CompactAtInputTokens,
		ClearToolUsesAtInputTokens:      c.ClearToolUsesAtInputTokens,
		ClearToolUsesKeep:               c.ClearToolUsesKeep,
		ClearToolUsesClearAtLeast:       c.ClearToolUsesClearAtLeast,
		AutoLowerEffortTurnCostMicrousd: lower,
	}, nil
}

func rejectNegativeAPIBot(raw []byte) error {
	var doc struct {
		ClaudeAPI struct {
			APIBot map[string]any `toml:"api_bot"`
		} `toml:"claude_api"`
		OpenAIAPI struct {
			APIBot map[string]any `toml:"api_bot"`
		} `toml:"openai_api"`
	}
	if _, err := toml.Decode(string(raw), &doc); err != nil {
		return err
	}
	for _, section := range []map[string]any{doc.ClaudeAPI.APIBot, doc.OpenAIAPI.APIBot} {
		for key, value := range section {
			if n, ok := value.(int64); ok && n < 0 && key != "total_cap_usd" {
				return fmt.Errorf("invalid value: integer `%d`, expected an unsigned integer for api_bot.%s", n, key)
			}
		}
	}
	return nil
}
