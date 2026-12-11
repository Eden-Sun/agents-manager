package buildcounts

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const (
	defaultMaxConcurrent = 2
	defaultCargoJobs     = 2
	defaultTestThreads   = 8
	defaultLeaseTTLSecs  = 180
	maxTestThreads       = 256
	maxCargoJobs         = 256
	minLeaseTTLSecs      = 10
	maxLeaseTTLSecs      = 24 * 60 * 60
	envMaxConcurrent     = "AM_BUILD_MAX_CONCURRENT"
)

type Build struct {
	MaxConcurrent int
	CargoJobs     int
	TestThreads   int
	LeaseTTLSecs  int64
	Remote        remotecargo.BuildRemote
}

type fileBuild struct {
	Build struct {
		MaxConcurrent *int64 `toml:"max_concurrent"`
		CargoJobs     *int64 `toml:"cargo_jobs"`
		TestThreads   *int64 `toml:"test_threads"`
		LeaseTTLSecs  *int64 `toml:"lease_ttl_secs"`
	} `toml:"build"`
}

func DefaultBuild() Build {
	return Build{MaxConcurrent: defaultMaxConcurrent, CargoJobs: defaultCargoJobs, TestThreads: defaultTestThreads, LeaseTTLSecs: defaultLeaseTTLSecs}
}

func unsigned(name string, v *int64, fallback int64) (int64, error) {
	if v == nil {
		return fallback, nil
	}
	if *v < 0 {
		return 0, fmt.Errorf("[build] %s: invalid value %d, expected usize", name, *v)
	}
	return *v, nil
}

func ParseBuild(raw []byte) (Build, error) {
	var f fileBuild
	if _, err := toml.Decode(string(raw), &f); err != nil {
		return Build{}, err
	}
	maxc, err := unsigned("max_concurrent", f.Build.MaxConcurrent, defaultMaxConcurrent)
	if err != nil {
		return Build{}, err
	}
	jobs, err := unsigned("cargo_jobs", f.Build.CargoJobs, defaultCargoJobs)
	if err != nil {
		return Build{}, err
	}
	used := jobs
	if used == 0 {
		used = defaultCargoJobs
	} else if used > maxCargoJobs {
		used = maxCargoJobs
	}
	if used != jobs {
		slog.Warn("[build] cargo_jobs 超出 1..=256，改用可用的值", "raw", jobs, "used", used)
	}
	threads, err := unsigned("test_threads", f.Build.TestThreads, defaultTestThreads)
	if err != nil {
		return Build{}, err
	}
	ttl, err := unsigned("lease_ttl_secs", f.Build.LeaseTTLSecs, defaultLeaseTTLSecs)
	if err != nil {
		return Build{}, err
	}
	if ttl < minLeaseTTLSecs || ttl > maxLeaseTTLSecs {
		return Build{}, fmt.Errorf("[build] lease_ttl_secs must be %d..=%d, got %d", minLeaseTTLSecs, maxLeaseTTLSecs, ttl)
	}
	remote, err := remotecargo.ParseBuildRemote(raw)
	if err != nil {
		return Build{}, err
	}
	return Build{MaxConcurrent: int(maxc), CargoJobs: int(used), TestThreads: int(threads), LeaseTTLSecs: ttl, Remote: remote}, nil
}

func resolveMaxConcurrent(env string, haveEnv bool, file int) uint64 {
	if haveEnv {
		if n, ok := parseUsize(strings.TrimSpace(env)); ok && n >= 1 {
			return n
		}
	}
	if file >= 1 {
		return uint64(file)
	}
	return defaultMaxConcurrent
}

func parseUsize(s string) (uint64, bool) {
	if rest, ok := strings.CutPrefix(s, "+"); ok && rest != "" && rest[0] != '+' {
		s = rest
	}
	n, err := strconv.ParseUint(s, 10, strconv.IntSize)
	return n, err == nil
}

func (b Build) EffectiveMaxConcurrent() uint64 {
	env, ok := os.LookupEnv(envMaxConcurrent)
	return resolveMaxConcurrent(env, ok, b.MaxConcurrent)
}

func (b Build) EffectiveTestThreads() int {
	return min(b.TestThreads, maxTestThreads)
}

func isSameMachine(host string) bool {
	switch strings.TrimSpace(host) {
	case "local", "127.0.0.1", "localhost":
		return true
	}
	return false
}

func (b Build) SameMachineSlotPool(home string) (string, uint64, bool) {
	return b.sameMachineSlotPool(b.EffectiveMaxConcurrent(), home)
}

func (b Build) sameMachineSlotPool(buildMax uint64, home string) (string, uint64, bool) {
	for _, t := range b.Remote.Targets() {
		if !isSameMachine(t.Host()) {
			continue
		}
		if !b.Remote.Enabled {
			return "", 0, false
		}
		n := uint64(t.MaxConcurrent())
		if n == 0 {
			n = buildMax
		}
		if n == 0 {
			return "", 0, false
		}
		return pathJoin(pathJoin(home, t.RemoteRoot()), ".slots"), n, true
	}
	return "", 0, false
}

func pathJoin(base, p string) string {
	return joinFor(runtime.GOOS, base, p)
}

func joinFor(goos, base, p string) string {
	if goos != "windows" {
		switch {
		case strings.HasPrefix(p, "/") || base == "":
			return p
		case strings.HasSuffix(base, "/"):
			return base + p
		}
		return base + "/" + p
	}
	switch {
	case base == "" || winPrefix(p) != "":
		return p
	case p != "" && isWinSep(p[0]):
		return winPrefix(base) + p
	case isWinSep(base[len(base)-1]) || (len(base) == 2 && winPrefix(base) == base && base[1] == ':'):
		return base + p
	}
	return base + `\` + p
}

func isWinSep(c byte) bool { return c == '\\' || c == '/' }

func winPrefix(p string) string {
	if len(p) >= 2 && p[1] == ':' && ('a' <= p[0]|0x20 && p[0]|0x20 <= 'z') {
		return p[:2]
	}
	if len(p) < 2 || !isWinSep(p[0]) || !isWinSep(p[1]) {
		return ""
	}
	end, seps := 2, 0
	for end < len(p) {
		if isWinSep(p[end]) {
			if seps++; seps == 2 {
				break
			}
		}
		end++
	}
	return p[:end]
}

var errBlankConfig = errors.New("config.toml 是空白的")

type ConfigFile struct {
	path string
	mu   sync.Mutex
	last Build
	bad  string
}

var configFiles sync.Map

func ConfigAt(path string) *ConfigFile {
	c, _ := configFiles.LoadOrStore(path, &ConfigFile{path: path, last: DefaultBuild()})
	return c.(*ConfigFile)
}

func (c *ConfigFile) Fresh() Build {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, err := os.ReadFile(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		return c.last
	}
	if err == nil && strings.TrimSpace(string(raw)) == "" {
		err = errBlankConfig
	}
	if err == nil {
		var b Build
		if _, err = config.Parse(raw); err == nil {
			b, err = ParseBuild(raw)
		}
		if err == nil {
			c.last, c.bad = b, ""
			return b
		}
	}
	if msg := err.Error(); msg != c.bad {
		c.bad = msg
		slog.Warn("config.toml 的 [build] 讀不了或解析失敗，沿用記憶體裡的值", "path", c.path, "error", msg)
	}
	return c.last
}
