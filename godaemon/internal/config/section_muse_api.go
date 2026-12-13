package config

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type MuseAPICfg struct {
	Enabled    bool   `toml:"enabled"`
	KeyFile    string `toml:"key_file"`
	SmallModel string `toml:"small_model"`
}

func (c MuseAPICfg) ToPort() ports.MuseAPIConfig {
	return ports.MuseAPIConfig{Enabled: c.Enabled, KeyFile: c.KeyFile, SmallModel: c.SmallModel}
}
