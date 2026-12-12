package cliupdate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	probeTimeoutLocal    = 10 * time.Second
	probeTimeoutRemote   = 20 * time.Second
	versionTimeoutLocal  = 20 * time.Second
	versionTimeoutRemote = 30 * time.Second
)

type Runner interface {
	Install(ctx context.Context, host, kind, target string, fence ports.HostFence) (string, error)
	InstallerBusy(ctx context.Context, host, kind string, fence ports.HostFence) (bool, error)
	Version(ctx context.Context, host, kind string, fence ports.HostFence) (string, error)
	Restart(ctx context.Context, scope reconcile.Scope, fence ports.HostFence) (map[string]any, error)
}

type HostResolver interface {
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
}

type BulkRestarter interface {
	SpawnScopedFenced(ctx context.Context, scope reconcile.Scope, fence ports.HostFence) (map[string]any, error)
}

type Real struct {
	exec      ports.HostExecPort
	hosts     HostResolver
	connected func(host string) bool
	bulk      BulkRestarter
}

var (
	_ Runner        = (*Real)(nil)
	_ BulkRestarter = (*reconcile.Bulk)(nil)
	_ Hosts         = (*hostauth.Manager)(nil)
	_ Upstream      = (*upstreamupdate.Watch)(nil)
)

func NewReal(exec ports.HostExecPort, resolver HostResolver, connected func(host string) bool, bulk BulkRestarter) (*Real, error) {
	if exec == nil || resolver == nil || connected == nil || bulk == nil {
		return nil, errors.New("cli update runner: every dependency is required")
	}
	return &Real{exec: exec, hosts: resolver, connected: connected, bulk: bulk}, nil
}

func (r *Real) run(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration) (ports.ExecResult, error) {
	return r.exec.Exec(ports.WithExecOutputLimit(ports.WithExecBudget(ctx, timeout), math.MaxInt64), fence, script, nil)
}

func exitStatus(code int) string {
	if code < 0 {
		return "terminated by signal"
	}
	return fmt.Sprintf("exit status: %d", code)
}

func (r *Real) localSh(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration) (string, error) {
	res, err := r.run(ctx, fence, script, timeout)
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("安裝指令超過 %d 秒沒結束，已中止", int64(timeout.Seconds()))
	}
	if err != nil {
		return "", fmt.Errorf("跑不起安裝指令：%w", err)
	}
	text := res.Stdout + res.Stderr
	if res.ExitCode != 0 {
		return "", fmt.Errorf("安裝指令失敗（%s）：%s", exitStatus(res.ExitCode), tail(text))
	}
	return text, nil
}

func (r *Real) remoteSh(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration, withPath bool) (string, error) {
	entry, ok := r.hosts.Resolve(fence.HostID)
	if !ok || entry.Generation != fence.Generation {
		return "", ports.NewPortError(ports.PortConflict, "stale host fence for "+fence.HostID)
	}
	if withPath {
		script = hosts.RemotePathPrefix(entry.Cfg.RemotePath) + script
	}
	res, err := r.run(ctx, fence, script, timeout)
	if res.ExitCode != 0 {
		why := res.Stderr
		if why == "" {
			why = "no stderr"
		}
		return "", fmt.Errorf("ssh %s failed (%s): %s", entry.Cfg.SSH, exitStatus(res.ExitCode), why)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("ssh to %s timed out after %ds", entry.Cfg.SSH, int64(timeout.Seconds()))
	}
	if err != nil {
		return "", fmt.Errorf("run ssh %s: %w", entry.Cfg.SSH, err)
	}
	return res.Stdout, nil
}

func (r *Real) Install(ctx context.Context, host, kind, target string, fence ports.HostFence) (string, error) {
	lock, ok := installLock(kind)
	if !ok {
		return "", &InstallError{Message: "不支援安裝 " + kind}
	}
	command, ok := installCommand(kind, target)
	if !ok {
		return "", &InstallError{Message: kind + " 安裝目標版本不合法：" + target}
	}
	script := LockedScript(lock, command)
	if host == hosts.LocalHost {
		out, err := r.localSh(ctx, fence, script, installTimeout(kind))
		if err != nil {
			return "", classifyInstallError(err.Error())
		}
		return out, nil
	}
	out, err := r.remoteSh(ctx, fence, script, installTimeout(kind), true)
	if err != nil {
		return "", classifyInstallError("在 " + host + " 安裝失敗（逾時的話那台的安裝可能還在跑）：" + tail(err.Error()))
	}
	return out, nil
}

func (r *Real) InstallerBusy(ctx context.Context, host, kind string, fence ports.HostFence) (bool, error) {
	lock, ok := installLock(kind)
	if !ok {
		return false, errors.New("不支援安裝 " + kind)
	}
	script := probeScript(lock)
	var out string
	var err error
	if host == hosts.LocalHost {
		out, err = r.localSh(ctx, fence, script, probeTimeoutLocal)
	} else {
		out, err = r.remoteSh(ctx, fence, script, probeTimeoutRemote, false)
	}
	if err != nil {
		return false, err
	}
	return parseProbe(out)
}

func versionScript(kind string) string {
	return strings.TrimRight(tools.LoginAbsSh(kind), " \t\r\n") +
		`; printf 'AM_VER=%s\n' "$([ -n "$p" ] && ` + muse.VersionEnvPrefix + ` "$p" --version 2>/dev/null </dev/null | head -1 | tr -d '\r')"`
}

func (r *Real) Version(ctx context.Context, host, kind string, fence ports.HostFence) (string, error) {
	script := versionScript(kind)
	var out string
	if host == hosts.LocalHost {
		res, err := r.run(ctx, fence, script, versionTimeoutLocal)
		if errors.Is(err, context.DeadlineExceeded) {
			return "", fmt.Errorf("`%s --version` timed out", kind)
		}
		if err != nil {
			return "", err
		}
		out = res.Stdout
	} else {
		if !r.connected(host) {
			return "", fmt.Errorf("host `%s` 未連線，讀不到磁碟上的 `%s` 版本", host, kind)
		}
		var err error
		if out, err = r.remoteSh(ctx, fence, script, versionTimeoutRemote, true); err != nil {
			return "", err
		}
	}
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if _, v, ok := strings.Cut(l, "AM_VER="); ok {
			line = strings.TrimSpace(v)
			break
		}
	}
	if v, ok := cliVersionString(line); ok {
		return v, nil
	}
	return "", fmt.Errorf("`%s --version` 回了「%s」，看不出版本", kind, strings.TrimSpace(out))
}

func (r *Real) Restart(ctx context.Context, scope reconcile.Scope, fence ports.HostFence) (map[string]any, error) {
	return r.bulk.SpawnScopedFenced(ctx, scope, fence)
}
