package gitsh

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	GitTimeout  = 60 * time.Second
	PushTimeout = 180 * time.Second

	rc = "__am_rc="

	pathFix = "export PATH=\"/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH\"\n" +
		"export NO_COLOR=1\nunset CLICOLOR_FORCE FORCE_COLOR CLICOLOR 2>/dev/null\n"
)

func WrapRemoteScript(full string) string {
	return "( " + full + "\n) 2>&1; printf '\\n" + rc + "%s\\n' \"$?\""
}

func ParseRemoteOutput(raw string) (string, int) {
	i := strings.LastIndex(raw, rc)
	if i < 0 {
		return raw, -1
	}
	code, err := strconv.ParseInt(strings.TrimSpace(raw[i+len(rc):]), 10, 32)
	if err != nil {
		return raw[:i], -1
	}
	return raw[:i], int(code)
}

type Out struct {
	Code   int
	Stdout string
	Stderr string
}

func (o Out) OK() bool { return o.Code == 0 }

func (o Out) Trimmed() string { return strings.TrimSpace(o.Stdout) }

func (o Out) Message() string {
	if e := strings.TrimSpace(o.Stderr); e != "" {
		return e
	}
	return strings.TrimSpace(o.Stdout)
}

type Runner struct {
	Auth   ports.HostAuthority
	Exec   ports.HostExecPort
	Remote func(host ports.HostID) (hosts.HostCfg, bool)
}

func (r Runner) Sh(ctx context.Context, host ports.HostID, script string, timeout time.Duration) (Out, error) {
	full := pathFix + script
	fence, err := r.Auth.Fence(ctx, host)
	if err != nil {
		return Out{}, err
	}
	if fence == nil {
		return Out{}, fmt.Errorf("unknown host `%s`", host)
	}
	execCtx := ports.WithExecOutputLimit(ports.WithExecBudget(ctx, timeout), math.MaxInt64)
	if host == hosts.LocalHost {
		res, err := r.Exec.Exec(execCtx, *fence, full, nil)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return Out{}, fmt.Errorf("git command timed out after %ds", int64(timeout/time.Second))
			}
			return Out{}, err
		}
		return Out{Code: res.ExitCode, Stdout: utf8lossy.String([]byte(res.Stdout)), Stderr: utf8lossy.String([]byte(res.Stderr))}, nil
	}
	cfg, ok := r.Remote(host)
	if !ok {
		return Out{}, fmt.Errorf("unknown host `%s`", host)
	}
	res, err := r.Exec.Exec(execCtx, *fence, hosts.RemotePathPrefix(cfg.RemotePath)+WrapRemoteScript(full), nil)
	if res.ExitCode != 0 {
		why := strings.TrimSpace(utf8lossy.String([]byte(res.Stderr)))
		if why == "" {
			why = "no stderr"
		}
		return Out{}, fmt.Errorf("ssh %s failed (exit status: %d): %s", cfg.SSH, res.ExitCode, why)
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return Out{}, fmt.Errorf("ssh to %s timed out after %ds", cfg.SSH, int64(timeout/time.Second))
		}
		return Out{}, err
	}
	body, code := ParseRemoteOutput(utf8lossy.String([]byte(res.Stdout)))
	return Out{Code: code, Stdout: body}, nil
}

func (r Runner) Git(ctx context.Context, host ports.HostID, dir string, args []string, timeout time.Duration) (Out, error) {
	var script strings.Builder
	script.WriteString("git -C " + hosts.SHQuote(dir))
	for _, a := range args {
		script.WriteString(" " + hosts.SHQuote(a))
	}
	return r.Sh(ctx, host, script.String(), timeout)
}
