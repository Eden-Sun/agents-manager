package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

const fileName = "config.toml"

type Config struct {
	ReleaseTriage ReleaseTriageCfg `toml:"release_triage"`
	Agents        AgentsConfig     `toml:"agents"`
	Server        ServerCfg        `toml:"server"`
	Identities    []IdentityCfg    `toml:"identities"`
}

type IdentityCfg struct {
	Name string            `toml:"name"`
	Host string            `toml:"host"`
	Env  map[string]string `toml:"env"`
}

type ServerCfg struct {
	ExternalAccess *bool `toml:"external_access"`
}

type ReleaseTriageCfg struct {
	Publish bool    `toml:"publish"`
	Repo    *string `toml:"repo"`
}

type AgentsConfig struct {
	FleetOperators []string `toml:"fleet_operators"`
}

func Load(dataDir string) (Config, error) {
	path := filepath.Join(dataDir, fileName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", path, err)
	}
	return Parse(raw)
}

func Parse(raw []byte) (Config, error) {
	var cfg Config
	if _, err := toml.Decode(string(raw), &cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", fileName, err)
	}
	return cfg, nil
}
