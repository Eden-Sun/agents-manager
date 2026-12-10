package config

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

type ClaudeAPICfg struct {
	Enabled   bool      `toml:"enabled"`
	KeyFile   string    `toml:"key_file"`
	Endpoint  string    `toml:"endpoint"`
	TimeoutMS uint64    `toml:"timeout_ms"`
	APIBot    APIBotCfg `toml:"api_bot"`
}

func defaultClaudeAPICfg() ClaudeAPICfg {
	return ClaudeAPICfg{
		KeyFile:   ports.DefaultClaudeAPIKeyFile,
		Endpoint:  ports.DefaultClaudeAPIEndpoint,
		TimeoutMS: ports.DefaultClaudeAPITimeoutMS,
		APIBot:    DefaultAPIBotCfg(),
	}
}

func (c ClaudeAPICfg) ToPort() ports.ClaudeAPIConfig {
	return ports.ClaudeAPIConfig{
		Enabled:   c.Enabled,
		KeyFile:   c.KeyFile,
		Endpoint:  c.Endpoint,
		TimeoutMS: c.TimeoutMS,
	}
}
