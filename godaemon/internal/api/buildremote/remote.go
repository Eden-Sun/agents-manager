package buildremote

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

func (rt *Runtime) remote() (config.BuildRemoteCfg, error) {
	cfg, err := rt.Config.Get()
	if err != nil {
		return config.BuildRemoteCfg{}, err
	}
	return cfg.Build.Remote, nil
}

func (rt *Runtime) settings(ctx context.Context) (map[string]any, error) {
	r, err := rt.remote()
	if err != nil {
		return nil, err
	}
	return rt.sanitized(ctx, r), nil
}

func (rt *Runtime) sanitized(ctx context.Context, r config.BuildRemoteCfg) map[string]any {
	target := remotecargo.TargetOf(r)
	return map[string]any{
		"enabled": r.Enabled, "host": r.Host, "user": r.User, "ssh_port": target.SSHPort(), "remote_root": r.RemoteRoot,
		"cargo_jobs": r.CargoJobs, "test_threads": r.TestThreads, "timeout_secs": r.TimeoutSecs,
		"shared_idle_hours": r.SharedIdleHours, "max_shared_dirs": r.MaxSharedDirs, "max_concurrent": r.MaxConcurrent,
		"password_set": rt.passwordSet(ctx, target), "hosts": extraHosts(r),
	}
}

func (rt *Runtime) passwordSet(ctx context.Context, target remotecargo.BuildTarget) bool {
	path, ok, err := target.PasswordFile(rt.DataDir)
	if err != nil || !ok {
		return false
	}
	st, err := rt.Files.Stat(ctx, path)
	return err == nil && st.Mode().IsRegular() && st.Size() > 0
}

func extraHosts(r config.BuildRemoteCfg) []map[string]any {
	out := []map[string]any{}
	for _, h := range r.Hosts {
		if !h.Enabled || strings.TrimSpace(h.Host) == "" {
			continue
		}
		one := config.BuildRemoteCfg{Host: h.Host, User: h.User, SSHPort: r.SSHPort, CargoJobs: r.CargoJobs, MaxConcurrent: r.MaxConcurrent}
		if h.SSHPort != nil {
			one.SSHPort = h.SSHPort
		}
		if h.CargoJobs != nil {
			one.CargoJobs = *h.CargoJobs
		}
		if h.MaxConcurrent != nil {
			one.MaxConcurrent = *h.MaxConcurrent
		}
		target := remotecargo.TargetOf(one)
		out = append(out, map[string]any{
			"target": target.Label(), "host": one.Host, "user": one.User, "ssh_port": target.SSHPort(),
			"cargo_jobs": one.CargoJobs, "max_concurrent": one.MaxConcurrent,
		})
	}
	return out
}

func (rt *Runtime) configured() (remotecargo.BuildTarget, error) {
	r, err := rt.remote()
	if err != nil {
		return remotecargo.BuildTarget{}, err
	}
	target := remotecargo.TargetOf(r)
	if strings.TrimSpace(r.Host) == "" || (strings.TrimSpace(r.User) == "" && !target.IsLocal()) {
		return remotecargo.BuildTarget{}, &ports.LcError{Kind: ports.LcBad, Message: "remote Cargo host 尚未設定"}
	}
	return target, nil
}

func (rt *Runtime) test(ctx context.Context) (map[string]any, error) {
	target, err := rt.configured()
	if err != nil {
		return nil, err
	}
	out, withPassword, err := rt.run(ctx, target, remotecargo.ProbeScript, remotecargo.ProbeTimeout)
	if err != nil {
		return nil, err
	}
	stderr := lossy(out.Stderr)
	if out.ExitCode != 0 {
		return nil, fmt.Errorf("ssh probe failed (exit %s): %s", exitCode(out), strings.TrimSpace(stderr))
	}
	stdout := lossy(out.Stdout)
	p := remotecargo.ParseProbe(stdout)
	return map[string]any{
		"ok": true, "output": strings.TrimSpace(stdout), "password_auth": withPassword,
		"os": orNull(p.OS), "arch": orNull(p.Arch), "cargo_path": orNull(p.CargoPath), "cargo_version": orNull(p.CargoVersion),
		"cargo_missing": p.CargoMissing(), "clippy_version": orNull(p.ClippyVersion), "clippy_missing": p.ClippyMissing(),
	}, nil
}

func (rt *Runtime) install(ctx context.Context) (map[string]any, error) {
	target, err := rt.configured()
	if err != nil {
		return nil, err
	}
	out, _, err := rt.run(ctx, target, remotecargo.InstallScript, remotecargo.InstallTimeout)
	if err != nil {
		return nil, err
	}
	stdout, stderr := strings.TrimSpace(lossy(out.Stdout)), strings.TrimSpace(lossy(out.Stderr))
	if out.ExitCode != 0 {
		if stderr == "" {
			stderr = stdout
		}
		return nil, fmt.Errorf("rustup install failed (exit %s): %s", exitCode(out), stderr)
	}
	p := remotecargo.ParseInstall(stdout)
	return map[string]any{
		"ok": true, "already_installed": p.AlreadyInstalled, "cargo_version": orNull(p.CargoVersion),
		"cc_missing": p.CCMissing, "clippy_missing": p.ClippyMissing, "output": stdout,
	}, nil
}

func (rt *Runtime) run(ctx context.Context, target remotecargo.BuildTarget, script string, limit time.Duration) (ports.ExecResult, bool, error) {
	mode, askpass := remotecargo.PasswordNone, ""
	var stdin []byte
	if !target.IsLocal() {
		secret, ok, err := rt.secret(ctx, target)
		if err != nil {
			return ports.ExecResult{}, false, err
		}
		if id := target.IdentityFile(); id != "" {
			if st, err := rt.Files.Stat(ctx, id); err != nil || !st.Mode().IsRegular() {
				return ports.ExecResult{}, false, target.IdentityMissing()
			}
		}
		if ok {
			if mode, askpass, err = rt.passwordMode(ctx); err != nil {
				return ports.ExecResult{}, false, err
			}
			stdin = []byte(secret)
		}
	}
	line, err := target.ShellLine(script, mode, askpass)
	if err != nil {
		return ports.ExecResult{}, false, err
	}
	out, err := rt.LocalExec(ports.WithExecBudget(ctx, limit), line, stdin)
	if errors.Is(err, context.DeadlineExceeded) {
		return out, false, fmt.Errorf("ssh 超過 %d 秒沒有結束，已中止", int(limit.Seconds()))
	}
	return out, stdin != nil, err
}

func (rt *Runtime) secret(ctx context.Context, target remotecargo.BuildTarget) (string, bool, error) {
	secret, ok, err := target.Secret(rt.DataDir, func(path string) ([]byte, error) {
		raw, err := rt.Files.ReadFile(ctx, path, 0)
		if err == nil && !utf8.Valid(raw) {
			return nil, errors.New("stream did not contain valid UTF-8")
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New(rustio.Format(err))
		}
		return raw, err
	})
	return secret, ok, err
}

func (rt *Runtime) passwordMode(ctx context.Context) (remotecargo.PasswordMode, string, error) {
	out, err := rt.LocalExec(ctx, remotecargo.PasswordModeScript, nil)
	if err != nil {
		return remotecargo.PasswordNone, "", err
	}
	mode, err := remotecargo.ParsePasswordMode(lossy(out.Stdout))
	if err != nil || mode != remotecargo.PasswordAskpass {
		return mode, "", err
	}
	path := remotecargo.AskpassPath(rt.DataDir)
	if cur, err := rt.Files.ReadFile(ctx, path, 0); err != nil || string(cur) != remotecargo.AskpassScript {
		if err := rt.Files.WriteFileAtomic(ctx, path, []byte(remotecargo.AskpassScript), 0o700); err != nil {
			return remotecargo.PasswordNone, "", errors.New(rustio.Format(err))
		}
	}
	if err := rt.Files.Chmod(ctx, path, 0o700); err != nil {
		return remotecargo.PasswordNone, "", errors.New(rustio.Format(err))
	}
	return mode, path, nil
}

func lossy(s string) string { return utf8lossy.String([]byte(s)) }

func exitCode(out ports.ExecResult) string {
	if out.ExitCode < 0 {
		return "None"
	}
	return "Some(" + strconv.Itoa(out.ExitCode) + ")"
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}
