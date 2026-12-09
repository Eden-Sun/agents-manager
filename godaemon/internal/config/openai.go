package config

import (
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

type OpenAIAPIBotCfg struct {
	Enabled             bool     `toml:"enabled"`
	MaxTurnCostMicrousd *uint64  `toml:"max_turn_cost_microusd"`
	TotalCapUSD         *float64 `toml:"total_cap_usd"`
	TotalCapSince       *string  `toml:"total_cap_since"`
}

type OpenAICfg struct {
	Enabled bool            `toml:"enabled"`
	KeyFile string          `toml:"key_file"`
	APIBot  OpenAIAPIBotCfg `toml:"api_bot"`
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
