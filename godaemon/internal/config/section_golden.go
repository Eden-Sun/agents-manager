package config

type GoldenCfg struct {
	RecordDir     *string `toml:"record_dir"`
	RedactContent bool    `toml:"redact_content"`
	Trace         bool    `toml:"trace"`
}

func DefaultGoldenCfg() GoldenCfg { return GoldenCfg{RedactContent: true} }
