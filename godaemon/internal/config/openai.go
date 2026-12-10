package config

import (
	"math"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

const DefaultOpenAIAPIKeyFile = "~/.config/agents-manager/openai-api-key"

type OpenAIAPIBotCfg struct {
	MaxAPICallsPerTurn  uint32   `toml:"max_api_calls_per_turn"`
	MaxRequestsPerHour  uint32   `toml:"max_requests_per_hour"`
	TurnTimeoutSecs     uint64   `toml:"turn_timeout_secs"`
	MaxOutputTokens     uint32   `toml:"max_output_tokens"`
	MaxCheckpointBytes  uint64   `toml:"max_checkpoint_bytes"`
	CommandTimeoutSecs  uint64   `toml:"command_timeout_secs"`
	MaxToolOutputBytes  uint64   `toml:"max_tool_output_bytes"`
	MaxTurnCostMicrousd *uint64  `toml:"max_turn_cost_microusd"`
	TotalCapUSD         *float64 `toml:"total_cap_usd"`
	TotalCapSince       *string  `toml:"total_cap_since"`
}

type OpenAICfg struct {
	Enabled bool            `toml:"enabled"`
	KeyFile string          `toml:"key_file"`
	APIBot  OpenAIAPIBotCfg `toml:"api_bot"`
}

func DefaultOpenAIAPIBotCfg() OpenAIAPIBotCfg {
	return OpenAIAPIBotCfg{
		MaxAPICallsPerTurn: defaultMaxAPICallsPerTurn,
		MaxRequestsPerHour: defaultMaxRequestsPerHour,
		TurnTimeoutSecs:    defaultTurnTimeoutSecs,
		MaxOutputTokens:    defaultMaxOutputTokens,
		MaxCheckpointBytes: defaultMaxCheckpointBytes,
		CommandTimeoutSecs: defaultCommandTimeoutSecs,
		MaxToolOutputBytes: defaultMaxToolOutputBytes,
	}
}

func defaultOpenAICfg() OpenAICfg {
	return OpenAICfg{KeyFile: DefaultOpenAIAPIKeyFile, APIBot: DefaultOpenAIAPIBotCfg()}
}

func (c OpenAIAPIBotCfg) Validated(enabled bool) (*APIBotLimits, error) {
	shared := DefaultAPIBotCfg()
	shared.Enabled = true
	shared.MaxAPICallsPerTurn = c.MaxAPICallsPerTurn
	shared.MaxRequestsPerHour = c.MaxRequestsPerHour
	shared.TurnTimeoutSecs = c.TurnTimeoutSecs
	shared.MaxOutputTokens = c.MaxOutputTokens
	shared.MaxCheckpointBytes = c.MaxCheckpointBytes
	shared.CommandTimeoutSecs = c.CommandTimeoutSecs
	shared.MaxToolOutputBytes = c.MaxToolOutputBytes
	shared.MaxTurnCostMicrousd = c.MaxTurnCostMicrousd
	shared.TotalCapUSD = c.TotalCapUSD
	shared.TotalCapSince = c.TotalCapSince
	if shared.MaxTurnCostMicrousd == nil {
		unlimited := uint64(math.MaxInt64)
		shared.MaxTurnCostMicrousd = &unlimited
	}
	return shared.Validated(enabled)
}

func OpenAIAPIEffortsForModel(model string) ([]string, bool) {
	switch strings.TrimSpace(model) {
	case "gpt-6-luna":
		return slices.Clone(EffortsForKind(kinds.OpenAIAPI)), true
	case "gpt-6.2-astra", "gpt-6.2-sol":
		return slices.Clone(EffortsForKind(kinds.ClaudeAPI)), true
	default:
		return nil, false
	}
}
