package config

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type MuseAPICfg struct {
	Enabled       bool   `toml:"enabled"`
	KeyFile       string `toml:"key_file"`
	AutoStop      bool   `toml:"auto_stop"`
	StopAt        string `toml:"stop_at"`
	CountSince    string `toml:"count_since,omitempty"`
	HideQuotaChip bool   `toml:"hide_quota_chip,omitempty"`
}

func defaultMuseAPICfg() MuseAPICfg {
	return MuseAPICfg{AutoStop: true, StopAt: ports.MuseAPIStopAtDefault}
}

func (c MuseAPICfg) ToPort() ports.MuseAPIConfig {
	return ports.MuseAPIConfig{Enabled: c.Enabled, KeyFile: c.KeyFile, AutoStop: c.AutoStop, StopAt: c.StopAt, CountSince: c.CountSince}
}
