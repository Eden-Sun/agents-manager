package config

const defaultChangelogKeyFile = "~/.config/agents-manager/anthropic-api-key"

type ChangelogTranslateCfg struct {
	Enabled       bool    `toml:"enabled"`
	Auto          bool    `toml:"auto"`
	KeyFile       string  `toml:"key_file"`
	Endpoint      string  `toml:"endpoint"`
	Model         string  `toml:"model"`
	Lang          string  `toml:"lang"`
	Effort        string  `toml:"effort"`
	TimeoutMS     *uint64 `toml:"timeout_ms"`
	MaxInputChars uint32  `toml:"max_input_chars"`
	MaxTokens     *uint32 `toml:"max_tokens"`
	MaxInFlight   uint32  `toml:"max_in_flight"`
	MaxQueued     uint32  `toml:"max_queued"`
	MaxPerHour    uint32  `toml:"max_per_hour"`
	MaxAttempts   uint32  `toml:"max_attempts"`
}

func DefaultChangelogTranslateCfg() ChangelogTranslateCfg {
	return ChangelogTranslateCfg{
		Auto:          true,
		KeyFile:       defaultChangelogKeyFile,
		Endpoint:      "https://api.anthropic.com/v1/messages",
		Model:         "claude-haiku-5-5",
		Lang:          "zh-Hant",
		Effort:        "low",
		MaxInputChars: 6000,
		MaxInFlight:   1,
		MaxQueued:     1,
		MaxPerHour:    0,
		MaxAttempts:   3,
	}
}

func (c ChangelogTranslateCfg) IsDefault() bool {
	d := DefaultChangelogTranslateCfg()
	return c.Enabled == d.Enabled && c.Auto == d.Auto && c.KeyFile == d.KeyFile && c.Endpoint == d.Endpoint && c.Model == d.Model &&
		c.Lang == d.Lang && c.Effort == d.Effort && c.TimeoutMS == nil && c.MaxInputChars == d.MaxInputChars && c.MaxTokens == nil &&
		c.MaxInFlight == d.MaxInFlight && c.MaxQueued == d.MaxQueued && c.MaxPerHour == d.MaxPerHour && c.MaxAttempts == d.MaxAttempts
}
