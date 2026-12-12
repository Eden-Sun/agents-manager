package herdrintegration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	statusTimeout  = 40 * time.Second
	installTimeout = 60 * time.Second
	noHerdrMark    = "AM_NO_HERDR"
)

type HostAuthority interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Resolve(host ports.HostID) (hostexec.HostEntry, bool)
}

type RealOps struct {
	Auth HostAuthority
	Exec ports.HostExecPort
}

var _ Ops = RealOps{}

func script(inner string) string {
	return tools.LoginAbsSh("herdr") + "\n[ -n \"$p\" ] || { echo '" + noHerdrMark + "'; exit 0; }\n" + inner + "\n"
}

func (r RealOps) run(ctx context.Context, host, script string, timeout time.Duration) (string, error) {
	var out string
	var err error
	if host == hosts.LocalHost {
		out, err = r.runLocal(ctx, script, timeout)
	} else {
		out, err = r.runRemote(ctx, host, script, timeout)
	}
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(strings.Split(out, "\n"), func(l string) bool { return strings.TrimSpace(l) == noHerdrMark }) {
		return "", errors.New("這台找不到 herdr")
	}
	return out, nil
}

func (r RealOps) runLocal(ctx context.Context, script string, timeout time.Duration) (string, error) {
	fence, err := r.Auth.CurrentFence(ctx, hosts.LocalHost)
	if err != nil {
		return "", err
	}
	if fence == nil {
		return "", fmt.Errorf("找不到主機 %s", hosts.LocalHost)
	}
	res, err := r.Exec.Exec(ports.WithExecBudget(ctx, timeout), *fence, script, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("超過 %d 秒沒結束，已中止", int64(timeout/time.Second))
	}
	if err != nil {
		return "", err
	}
	text := res.Stdout + res.Stderr
	if res.ExitCode != 0 {
		return "", fmt.Errorf("退出 exit status: %d：%s", res.ExitCode, tail(text))
	}
	return text, nil
}

func (r RealOps) runRemote(ctx context.Context, host, script string, timeout time.Duration) (string, error) {
	entry, ok := r.Auth.Resolve(host)
	if !ok {
		return "", fmt.Errorf("找不到主機 %s", host)
	}
	fence := ports.HostFence{HostID: host, Generation: entry.Generation}
	res, err := r.Exec.Exec(ports.WithExecBudget(ctx, timeout), fence, hosts.RemotePathPrefix(entry.Cfg.RemotePath)+script, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("ssh to %s timed out after %ds", entry.Cfg.SSH, int64(timeout/time.Second))
	}
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		stderr := strings.TrimSpace(res.Stderr)
		if stderr == "" {
			stderr = "no stderr"
		}
		return "", fmt.Errorf("ssh %s failed (exit status: %d): %s", entry.Cfg.SSH, res.ExitCode, stderr)
	}
	return res.Stdout, nil
}

func (r RealOps) Status(ctx context.Context, host string) (string, error) {
	return r.run(ctx, host, script(`"$p" integration status 2>&1`), statusTimeout)
}

func (r RealOps) Install(ctx context.Context, host, name string) (string, error) {
	if !slices.Contains(Tracked, name) {
		return "", errors.New("不支援的 integration：" + name)
	}
	return r.run(ctx, host, script(`"$p" integration install `+name+` 2>&1`), installTimeout)
}
