package buildremote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
)

const (
	maxTimeoutSecs   uint64 = 24 * 3600
	maxConcurrent    uint64 = 64
	maxCargoJobs     uint64 = 64
	defaultCargoJobs uint64 = 4
	maxTestThreads   uint64 = 256
	defaultSSHPort   uint16 = 22
)

type settingsInput struct {
	_               struct{} `serde:"RemoteBuildInput"`
	Enabled         bool     `json:"enabled"`
	Host            string   `json:"host"`
	User            string   `json:"user"`
	SSHPort         uint16   `json:"ssh_port" serde:"default"`
	RemoteRoot      string   `json:"remote_root" serde:"default"`
	CargoJobs       uint64   `json:"cargo_jobs" serde:"default"`
	TestThreads     *uint64  `json:"test_threads" serde:"default"`
	TimeoutSecs     *uint64  `json:"timeout_secs" serde:"default"`
	SharedIdleHours *uint64  `json:"shared_idle_hours" serde:"default"`
	MaxSharedDirs   *uint64  `json:"max_shared_dirs" serde:"default"`
	MaxConcurrent   *uint64  `json:"max_concurrent" serde:"default"`
	Password        *string  `json:"password" serde:"default"`
}

func putSettings(w http.ResponseWriter, r *http.Request) {
	if isWindows {
		writeWindowsUnsupported(w)
		return
	}
	rt := current.Load()
	if rt == nil {
		deps.Proxy(w, r)
		return
	}
	in := settingsInput{SSHPort: defaultSSHPort}
	if err := axumjson.Body(r, &in); err != nil {
		if !axumjson.WriteRefused(w, err) {
			deps.Proxy(w, r)
		}
		return
	}
	body, err := rt.put(context.WithoutCancel(r.Context()), in)
	answer(w, body, err)
}

func bad(message string) error { return &ports.LcError{Kind: ports.LcBad, Message: message} }

func (in *settingsInput) check() error {
	in.Host, in.User, in.RemoteRoot = strings.TrimSpace(in.Host), strings.TrimSpace(in.User), strings.TrimSpace(in.RemoteRoot)
	local := remotecargo.TargetOf(config.BuildRemoteCfg{Host: in.Host}).IsLocal()
	if in.Enabled && (in.Host == "" || in.User == "" && !local) {
		return bad("remote Cargo 啟用時 host 與 user 都必填（本機執行器 host = \"local\" 不用 user）")
	}
	if err := remotecargo.ValidateTarget(in.Host, in.User, in.RemoteRoot); err != nil {
		return bad(err.Error())
	}
	if in.SSHPort == 0 {
		return bad("ssh_port must be 1..65535")
	}
	if in.SharedIdleHours != nil && *in.SharedIdleHours == 0 {
		return bad("shared_idle_hours 至少 1（要清就把 max_shared_dirs 設小）")
	}
	if in.MaxConcurrent != nil && *in.MaxConcurrent > maxConcurrent {
		return bad(fmt.Sprintf("max_concurrent 最多 %d（0＝依遠端核數與 RAM 自動算）", maxConcurrent))
	}
	if in.TimeoutSecs != nil && *in.TimeoutSecs > maxTimeoutSecs {
		return bad(fmt.Sprintf("timeout_secs 最多 %d 秒（0＝不設上限）", maxTimeoutSecs))
	}
	return nil
}

func (in *settingsInput) apply(r *config.BuildRemoteCfg) {
	port := in.SSHPort
	r.Enabled, r.Host, r.User, r.SSHPort, r.RemoteRoot = in.Enabled, in.Host, in.User, &port, in.RemoteRoot
	if r.RemoteRoot == "" {
		r.RemoteRoot = config.DefaultBuildCfg().Remote.RemoteRoot
	}
	r.CargoJobs = min(in.CargoJobs, maxCargoJobs)
	if in.CargoJobs == 0 {
		r.CargoJobs = defaultCargoJobs
	}
	r.TestThreads = min(orCurrent(in.TestThreads, r.TestThreads), maxTestThreads)
	r.TimeoutSecs = orCurrent(in.TimeoutSecs, r.TimeoutSecs)
	r.SharedIdleHours = orCurrent(in.SharedIdleHours, r.SharedIdleHours)
	r.MaxSharedDirs = orCurrent(in.MaxSharedDirs, r.MaxSharedDirs)
	r.MaxConcurrent = orCurrent(in.MaxConcurrent, r.MaxConcurrent)
}

func orCurrent(v *uint64, now uint64) uint64 {
	if v == nil {
		return now
	}
	return *v
}

func (rt *Runtime) put(ctx context.Context, in settingsInput) (map[string]any, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	remote, err := rt.commit(ctx, in.Password, in.apply)
	if errors.Is(err, config.ErrConfigChangedOnDisk) {
		return nil, ports.NewLcConflict("config_changed_on_disk", map[string]any{
			"config_written": false, "retryable": true,
			"message": "config.toml 在這次寫入之前被手改了，這次沒有寫入；請重送同一個請求",
		})
	}
	if err != nil {
		return nil, errors.New("store remote Cargo settings: " + err.Error())
	}
	return rt.sanitized(ctx, remote), nil
}

var commitLock sync.Mutex

func (rt *Runtime) commit(ctx context.Context, password *string, apply func(*config.BuildRemoteCfg)) (config.BuildRemoteCfg, error) {
	commitLock.Lock()
	defer commitLock.Unlock()
	var staged string
	var remote config.BuildRemoteCfg
	err := rt.Config.Update(ctx, func(cfg *config.Config) error {
		old := cfg.Build.Remote
		apply(&cfg.Build.Remote)
		if password != nil {
			if *password != "" {
				record := remotecargo.TargetOf(cfg.Build.Remote).PasswordRecord(*password)
				var err error
				staged, err = rt.stagePassword(ctx, record)
				if err != nil {
					return errors.New(rustio.Format(err))
				}
			}
			cfg.Build.Remote.PasswordID = &staged
		} else if strings.TrimSpace(old.Host) != strings.TrimSpace(cfg.Build.Remote.Host) || old.User != cfg.Build.Remote.User || remotecargo.TargetOf(old).SSHPort() != remotecargo.TargetOf(cfg.Build.Remote).SSHPort() {
			cleared := ""
			cfg.Build.Remote.PasswordID = &cleared
		}
		remote = cfg.Build.Remote
		return nil
	})
	if err != nil {
		if staged != "" {
			_ = rt.Files.Remove(ctx, rt.passwordPath(staged))
		}
		return config.BuildRemoteCfg{}, err
	}
	if err := rt.removeUnusedPasswords(ctx, remote); err != nil {
		slog.Warn("remote Cargo: 清掉沒在用的舊密碼檔失敗", "error", err)
	}
	return remote, nil
}

func (rt *Runtime) passwordPath(id string) string {
	return filepath.Join(rt.DataDir, remotecargo.PasswordFileName+"."+id)
}

func (rt *Runtime) stagePassword(ctx context.Context, password string) (string, error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(nonce[:])
	path := rt.passwordPath(id)
	tmp := path + ".tmp"
	err := rt.writePrivate(ctx, tmp, password)
	if err == nil {
		err = rt.Files.Rename(ctx, tmp, path)
	}
	if err != nil {
		_ = rt.Files.Remove(ctx, tmp)
		_ = rt.Files.Remove(ctx, path)
		return "", err
	}
	return id, nil
}

func (rt *Runtime) writePrivate(ctx context.Context, path, text string) error {
	h, err := rt.Files.OpenAppendPrivate(ctx, path)
	if err != nil {
		return err
	}
	err = h.Append(ctx, []byte(text))
	if err == nil {
		err = h.Sync(ctx)
	}
	return errors.Join(err, h.Close())
}

func (rt *Runtime) removeUnusedPasswords(ctx context.Context, remote config.BuildRemoteCfg) error {
	keep, _, err := remotecargo.TargetOf(remote).PasswordFile(rt.DataDir)
	if err != nil {
		return err
	}
	entries, err := rt.Files.ReadDir(ctx, rt.DataDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(rt.DataDir, name)
		if path == keep || name != remotecargo.PasswordFileName && !strings.HasPrefix(name, remotecargo.PasswordFileName+".") {
			continue
		}
		if err := rt.Files.Remove(ctx, path); err != nil {
			return err
		}
	}
	return nil
}
