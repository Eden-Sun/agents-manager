package config

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/BurntSushi/toml"
)

const (
	MinBuildLeaseTTLSecs uint64 = 10
	MaxBuildLeaseTTLSecs uint64 = 24 * 60 * 60
	MaxBuildCargoJobs    uint64 = 256

	defaultBuildCargoJobs    uint64 = 2
	defaultBuildLeaseTTLSecs uint64 = 180
)

type BuildCfg struct {
	MaxConcurrent uint64         `toml:"max_concurrent"`
	CargoJobs     uint64         `toml:"cargo_jobs"`
	TestThreads   uint64         `toml:"test_threads"`
	LeaseTTLSecs  *uint64        `toml:"lease_ttl_secs"`
	Remote        BuildRemoteCfg `toml:"remote"`
}

type BuildRemoteCfg struct {
	Enabled         bool                 `toml:"enabled"`
	Host            string               `toml:"host"`
	User            string               `toml:"user"`
	SSHPort         *uint16              `toml:"ssh_port"`
	RemoteRoot      string               `toml:"remote_root"`
	CargoJobs       uint64               `toml:"cargo_jobs"`
	TestThreads     uint64               `toml:"test_threads"`
	TimeoutSecs     uint64               `toml:"timeout_secs"`
	SharedIdleHours uint64               `toml:"shared_idle_hours"`
	MaxSharedDirs   uint64               `toml:"max_shared_dirs"`
	MaxSharedGB     uint64               `toml:"max_shared_gb"`
	MaxConcurrent   uint64               `toml:"max_concurrent"`
	PasswordID      *string              `toml:"password_id"`
	IdentityFile    string               `toml:"identity_file,omitempty"`
	MaxLoad         float64              `toml:"max_load,omitdefault=0.0"`
	Hosts           []BuildRemoteHostCfg `toml:"hosts,omitempty"`
}

type BuildRemoteHostCfg struct {
	Enabled         bool     `toml:"enabled"`
	Host            string   `toml:"host"`
	User            string   `toml:"user,omitempty"`
	SSHPort         *uint16  `toml:"ssh_port"`
	RemoteRoot      *string  `toml:"remote_root"`
	CargoJobs       *uint64  `toml:"cargo_jobs"`
	TestThreads     *uint64  `toml:"test_threads"`
	SharedIdleHours *uint64  `toml:"shared_idle_hours"`
	MaxSharedDirs   *uint64  `toml:"max_shared_dirs"`
	MaxConcurrent   *uint64  `toml:"max_concurrent"`
	IdentityFile    *string  `toml:"identity_file"`
	MaxLoad         *float64 `toml:"max_load"`
}

var (
	ownedBuildKeys       = map[string]bool{"max_concurrent": true, "cargo_jobs": true, "test_threads": true, "lease_ttl_secs": true}
	ownedBuildRemoteKeys = map[string]bool{"enabled": true, "host": true, "user": true, "ssh_port": true, "remote_root": true, "cargo_jobs": true,
		"test_threads": true, "timeout_secs": true, "shared_idle_hours": true, "max_shared_dirs": true, "max_shared_gb": true,
		"max_concurrent": true, "password_id": true, "identity_file": true, "max_load": true}
	ownedBuildHostKeys = map[string]bool{"enabled": true, "host": true, "user": true, "ssh_port": true, "remote_root": true, "cargo_jobs": true,
		"test_threads": true, "shared_idle_hours": true, "max_shared_dirs": true, "max_concurrent": true, "identity_file": true, "max_load": true}
)

func ownedBuildPath(parts []string) bool {
	switch {
	case len(parts) == 0:
		return true
	case parts[0] != "remote":
		return len(parts) == 1 && ownedBuildKeys[parts[0]]
	case len(parts) == 1:
		return true
	case parts[1] != "hosts":
		return len(parts) == 2 && ownedBuildRemoteKeys[parts[1]]
	}
	return len(parts) == 2 || len(parts) == 3 && ownedBuildHostKeys[parts[2]]
}

func DefaultBuildCfg() BuildCfg {
	ttl, port := defaultBuildLeaseTTLSecs, uint16(defaultSSHPort)
	return BuildCfg{
		MaxConcurrent: 2,
		CargoJobs:     defaultBuildCargoJobs,
		TestThreads:   8,
		LeaseTTLSecs:  &ttl,
		Remote: BuildRemoteCfg{
			SSHPort:         &port,
			RemoteRoot:      ".cache/agents-manager/remote-cargo",
			CargoJobs:       4,
			TestThreads:     8,
			TimeoutSecs:     12 * 60,
			SharedIdleHours: 3,
			MaxSharedDirs:   12,
			MaxSharedGB:     20,
		},
	}
}

func (b *BuildCfg) finish(text string) error {
	if raw := b.CargoJobs; raw == 0 || raw > MaxBuildCargoJobs {
		b.CargoJobs = min(raw, MaxBuildCargoJobs)
		if raw == 0 {
			b.CargoJobs = defaultBuildCargoJobs
		}
		slog.Warn("[build] cargo_jobs 超出 1..=256，改用可用的值", "raw", raw, "used", b.CargoJobs)
	}
	if secs := *b.LeaseTTLSecs; secs < MinBuildLeaseTTLSecs || secs > MaxBuildLeaseTTLSecs {
		return fmt.Errorf("[build] lease_ttl_secs must be %d..=%d, got %d", MinBuildLeaseTTLSecs, MaxBuildLeaseTTLSecs, secs)
	}
	var given struct {
		Build struct {
			Remote struct {
				Hosts []struct {
					Enabled *bool   `toml:"enabled"`
					Host    *string `toml:"host"`
				} `toml:"hosts"`
			} `toml:"remote"`
		} `toml:"build"`
	}
	if _, err := toml.Decode(text, &given); err != nil {
		return err
	}
	for i, h := range given.Build.Remote.Hosts {
		if h.Host == nil {
			return errors.New("missing field `host`")
		}
		b.Remote.Hosts[i].Enabled = h.Enabled == nil || *h.Enabled
	}
	return nil
}
