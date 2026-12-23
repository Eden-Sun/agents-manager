package config

import (
	"fmt"
	"log/slog"
)

const (
	MinBuildLeaseTTLSecs uint64 = 10
	MaxBuildLeaseTTLSecs uint64 = 24 * 60 * 60
	MaxBuildCargoJobs    uint64 = 256

	defaultBuildCargoJobs    uint64 = 2
	defaultBuildLeaseTTLSecs uint64 = 180
)

type BuildCfg struct {
	MaxConcurrent uint64  `toml:"max_concurrent"`
	CargoJobs     uint64  `toml:"cargo_jobs"`
	TestThreads   uint64  `toml:"test_threads"`
	LeaseTTLSecs  *uint64 `toml:"lease_ttl_secs"`
}

var ownedBuildKeys = map[string]bool{"max_concurrent": true, "cargo_jobs": true, "test_threads": true, "lease_ttl_secs": true}

func ownedBuildPath(parts []string) bool {
	return len(parts) == 0 || len(parts) == 1 && ownedBuildKeys[parts[0]]
}

func DefaultBuildCfg() BuildCfg {
	ttl := defaultBuildLeaseTTLSecs
	return BuildCfg{MaxConcurrent: 2, CargoJobs: defaultBuildCargoJobs, TestThreads: 8, LeaseTTLSecs: &ttl}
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
	return nil
}
