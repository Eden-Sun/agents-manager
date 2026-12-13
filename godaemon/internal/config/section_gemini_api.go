package config

const DefaultGeminiAPIKeyFile = "~/.config/agents-manager/gemini-api-key"

type GeminiCfg struct {
	Enabled          bool     `toml:"enabled"`
	KeyFile          string   `toml:"key_file"`
	BalanceAnchorUSD *float64 `toml:"balance_anchor_usd"`
	BalanceAnchorAt  *string  `toml:"balance_anchor_at"`
}

func DefaultGeminiCfg() GeminiCfg {
	return GeminiCfg{KeyFile: DefaultGeminiAPIKeyFile}
}
