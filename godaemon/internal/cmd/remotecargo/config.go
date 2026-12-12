package remotecargo

import (
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
)

const localBuildHost = "local"

type remoteCfg struct {
	Enabled         bool      `toml:"enabled"`
	Host            string    `toml:"host"`
	User            string    `toml:"user"`
	SSHPort         uint16    `toml:"ssh_port"`
	RemoteRoot      string    `toml:"remote_root"`
	CargoJobs       int       `toml:"cargo_jobs"`
	TestThreads     int       `toml:"test_threads"`
	TimeoutSecs     uint64    `toml:"timeout_secs"`
	SharedIdleHours uint64    `toml:"shared_idle_hours"`
	MaxSharedDirs   int       `toml:"max_shared_dirs"`
	MaxSharedGB     uint64    `toml:"max_shared_gb"`
	MaxConcurrent   int       `toml:"max_concurrent"`
	IdentityFile    string    `toml:"identity_file"`
	MaxLoad         float64   `toml:"max_load"`
	PasswordID      *string   `toml:"password_id"`
	Hosts           []hostCfg `toml:"hosts"`
}

type hostCfg struct {
	Enabled         *bool    `toml:"enabled"`
	Host            *string  `toml:"host"`
	User            *string  `toml:"user"`
	SSHPort         *uint16  `toml:"ssh_port"`
	RemoteRoot      *string  `toml:"remote_root"`
	CargoJobs       *int     `toml:"cargo_jobs"`
	TestThreads     *int     `toml:"test_threads"`
	SharedIdleHours *uint64  `toml:"shared_idle_hours"`
	MaxSharedDirs   *int     `toml:"max_shared_dirs"`
	MaxConcurrent   *int     `toml:"max_concurrent"`
	IdentityFile    *string  `toml:"identity_file"`
	MaxLoad         *float64 `toml:"max_load"`
}

type fileCfg struct {
	Build struct {
		Remote remoteCfg `toml:"remote"`
	} `toml:"build"`
}

func defaultRemote() remoteCfg {
	return remoteCfg{
		SSHPort:         22,
		RemoteRoot:      ".cache/agents-manager/remote-cargo",
		CargoJobs:       4,
		TestThreads:     8,
		TimeoutSecs:     12 * 60,
		SharedIdleHours: 3,
		MaxSharedDirs:   12,
		MaxSharedGB:     20,
	}
}

func parseRemote(raw []byte) (remoteCfg, error) {
	cfg := fileCfg{}
	cfg.Build.Remote = defaultRemote()
	if _, err := toml.Decode(string(raw), &cfg); err != nil {
		return remoteCfg{}, err
	}
	for _, h := range cfg.Build.Remote.Hosts {
		if h.Host == nil {
			return remoteCfg{}, errors.New("missing field `host`")
		}
	}
	return cfg.Build.Remote, nil
}

func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}

func (r remoteCfg) isLocal() bool {
	return r.Host == localBuildHost
}

func (r remoteCfg) targetLabel() string {
	if r.isLocal() {
		return localBuildHost
	}
	return fmt.Sprintf("%s@%s:%d", r.User, r.Host, r.SSHPort)
}

func (r remoteCfg) targets() []remoteCfg {
	base := r
	base.Hosts = nil
	var out []remoteCfg
	if strings.TrimSpace(base.Host) != "" {
		out = append(out, base)
	}
	for _, h := range r.Hosts {
		enabled := h.Enabled == nil || *h.Enabled
		if !enabled || h.Host == nil || strings.TrimSpace(*h.Host) == "" {
			continue
		}
		t := base
		t.Host = *h.Host
		t.User = derefOr(h.User, "")
		t.PasswordID = new(string)
		t.SSHPort = derefOr(h.SSHPort, base.SSHPort)
		t.RemoteRoot = derefOr(h.RemoteRoot, base.RemoteRoot)
		t.CargoJobs = derefOr(h.CargoJobs, base.CargoJobs)
		t.TestThreads = derefOr(h.TestThreads, base.TestThreads)
		t.SharedIdleHours = derefOr(h.SharedIdleHours, base.SharedIdleHours)
		t.MaxSharedDirs = derefOr(h.MaxSharedDirs, base.MaxSharedDirs)
		t.MaxConcurrent = derefOr(h.MaxConcurrent, base.MaxConcurrent)
		t.IdentityFile = derefOr(h.IdentityFile, base.IdentityFile)
		t.MaxLoad = derefOr(h.MaxLoad, base.MaxLoad)
		out = append(out, t)
	}
	return out
}

func derefOr[T any](p *T, fallback T) T {
	if p == nil {
		return fallback
	}
	return *p
}

func checkTarget(h remoteCfg) error {
	if h.isLocal() {
		if runtime.GOOS != "linux" {
			return errors.New("本機執行器（host = \"local\"）只支援 Linux：守門要 flock 與 /proc")
		}
		return validateTarget("", "", strings.TrimSpace(h.RemoteRoot))
	}
	host, user := strings.TrimSpace(h.Host), strings.TrimSpace(h.User)
	if host == "" || user == "" {
		return errors.New("host／user 是空的")
	}
	if err := validateTarget(host, user, strings.TrimSpace(h.RemoteRoot)); err != nil {
		return err
	}
	if h.SSHPort == 0 {
		return errors.New("ssh_port 不能是 0")
	}
	return nil
}

func validateTarget(host, user, root string) error {
	if !allBytes(host, isHostByte) || strings.HasPrefix(host, "-") {
		return errors.New("remote Cargo host 含不支援的字元")
	}
	if !allBytes(user, isUserByte) || strings.HasPrefix(user, "-") {
		return errors.New("remote Cargo user 含不支援的字元")
	}
	if root != "" && (!allBytes(root, isRootByte) || strings.Contains(root, "..") || strings.HasPrefix(root, "-")) {
		return errors.New("remote_root 只能使用英數、._-/，不可含 ..，也不可以 - 開頭")
	}
	return nil
}

func allBytes(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isHostByte(c byte) bool {
	return isAlnum(c) || c == '.' || c == '-' || c == '_' || c == ':'
}

func isUserByte(c byte) bool {
	return isAlnum(c) || c == '.' || c == '-' || c == '_'
}

func isRootByte(c byte) bool {
	return isAlnum(c) || c == '.' || c == '-' || c == '_' || c == '/'
}
