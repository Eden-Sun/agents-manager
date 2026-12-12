package config

const DefaultGeminiAPIKeyFile = "~/.config/agents-manager/gemini-api-key"

type GeminiCfg struct {
	Enabled bool   `toml:"enabled"`
	KeyFile string `toml:"key_file"`
}

func DefaultGeminiCfg() GeminiCfg {
	return GeminiCfg{KeyFile: DefaultGeminiAPIKeyFile}
}
