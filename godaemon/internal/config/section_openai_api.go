package config

import (
	"math"
	"slices"
)

const DefaultOpenAIAPIKeyFile = "~/.config/agents-manager/openai-api-key"

type OpenAICfg struct {
	Enabled                       bool            `toml:"enabled"`
	KeyFile                       string          `toml:"key_file"`
	BalanceAnchorUSD              *float64        `toml:"balance_anchor_usd"`
	BalanceAnchorAt               *string         `toml:"balance_anchor_at"`
	ConsoleBalanceEnabled         bool            `toml:"console_balance_enabled"`
	ConsoleBalanceIntervalMinutes uint64          `toml:"console_balance_interval_minutes"`
	ConsoleStateFile              string          `toml:"console_state_file"`
	ConsoleOrgID                  *string         `toml:"console_org_id"`
	APIBot                        OpenAIAPIBotCfg `toml:"api_bot"`
	VoiceInput                    VoiceInputCfg   `toml:"voice_input"`
	VoiceOutput                   VoiceOutputCfg  `toml:"voice_output"`
}

type VoiceInputCfg struct {
	Enabled  bool   `toml:"enabled"`
	Provider string `toml:"provider"`
	Backup   *bool  `toml:"backup"`
	Language string `toml:"language"`
}

var VoiceInputLanguages = []string{"zh-tw", "zh-cn", "en", "ja", "auto"}

func (v VoiceInputCfg) EffectiveLanguage() string {
	if slices.Contains(VoiceInputLanguages, v.Language) {
		return v.Language
	}
	return VoiceInputLanguages[0]
}

func (v VoiceInputCfg) EffectiveProvider() string {
	if v.Provider == "gemini" {
		return "gemini"
	}
	return "openai"
}

func (v VoiceInputCfg) EffectiveBackup() bool {
	return v.Backup == nil || *v.Backup
}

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

func DefaultOpenAIAPIBotCfg() OpenAIAPIBotCfg {
	d := DefaultAPIBotCfg()
	return OpenAIAPIBotCfg{
		MaxAPICallsPerTurn: d.MaxAPICallsPerTurn,
		MaxRequestsPerHour: d.MaxRequestsPerHour,
		TurnTimeoutSecs:    d.TurnTimeoutSecs,
		MaxOutputTokens:    d.MaxOutputTokens,
		MaxCheckpointBytes: d.MaxCheckpointBytes,
		CommandTimeoutSecs: d.CommandTimeoutSecs,
		MaxToolOutputBytes: d.MaxToolOutputBytes,
	}
}

func DefaultOpenAICfg() OpenAICfg {
	return OpenAICfg{
		KeyFile:                       DefaultOpenAIAPIKeyFile,
		ConsoleBalanceEnabled:         true,
		ConsoleBalanceIntervalMinutes: 30,
		ConsoleStateFile:              "~/.config/agents-manager/openai-console-state.json",
		APIBot:                        DefaultOpenAIAPIBotCfg(),
		VoiceInput:                    VoiceInputCfg{Enabled: true},
		VoiceOutput:                   DefaultVoiceOutputCfg(),
	}
}

func (o OpenAIAPIBotCfg) asShared() APIBotCfg {
	s := DefaultAPIBotCfg()
	s.Enabled = true
	s.MaxAPICallsPerTurn = o.MaxAPICallsPerTurn
	s.MaxRequestsPerHour = o.MaxRequestsPerHour
	s.TurnTimeoutSecs = o.TurnTimeoutSecs
	s.MaxOutputTokens = o.MaxOutputTokens
	s.MaxCheckpointBytes = o.MaxCheckpointBytes
	s.CommandTimeoutSecs = o.CommandTimeoutSecs
	s.MaxToolOutputBytes = o.MaxToolOutputBytes
	s.MaxTurnCostMicrousd = o.MaxTurnCostMicrousd
	s.TotalCapUSD = o.TotalCapUSD
	s.TotalCapSince = o.TotalCapSince
	return s
}

func (o OpenAIAPIBotCfg) Validated(enabled bool) (*APIBotLimits, error) {
	s := o.asShared()
	if s.MaxTurnCostMicrousd == nil {
		v := uint64(math.MaxInt64)
		s.MaxTurnCostMicrousd = &v
	}
	return s.Validated(enabled)
}
