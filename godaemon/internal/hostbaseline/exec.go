package hostbaseline

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	WriteTimeout   = 60 * time.Second
	sshExecTimeout = 30 * time.Second
)

func (s *Service) runScript(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration, what string) (string, error) {
	res, err := s.execScript(ctx, fence, script, timeout, what)
	return res.Stdout, err
}

func (s *Service) execScript(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration, what string) (ports.ExecResult, error) {
	ctx = ports.WithExecBudget(ctx, timeout)
	if fence.HostID == hosts.LocalHost {
		res, err := s.d.Exec.Exec(ctx, fence, script, nil)
		if errors.Is(err, context.DeadlineExceeded) {
			return res, ports.NewPortErrorCause(ports.PortUnavailable, what+" timed out", err)
		}
		return res, err
	}
	entry, ok := s.d.Auth.Resolve(fence.HostID)
	if !ok || entry.Generation != fence.Generation {
		return ports.ExecResult{}, ports.NewPortError(ports.PortConflict, "stale host fence for "+fence.HostID)
	}
	target := entry.Cfg.SSH
	res, err := s.d.Exec.Exec(ctx, fence, hosts.RemotePathPrefix(entry.Cfg.RemotePath)+script, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return res, ports.NewPortErrorCause(ports.PortUnavailable, fmt.Sprintf("ssh to %s timed out after %ds", target, int(timeout.Seconds())), err)
	}
	if res.ExitCode != 0 {
		msg := res.Stderr
		if msg == "" {
			msg = "no stderr"
		}
		return res, ports.NewPortErrorCause(ports.PortFailed, fmt.Sprintf("ssh %s failed (exit status: %d): %s", target, res.ExitCode, msg), err)
	}
	return res, err
}

func (s *Service) runIfCurrent(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration) (string, error) {
	var out string
	ran, err := s.d.Auth.RunIfCurrent(ctx, fence, func(ctx context.Context) (err error) {
		out, err = s.runScript(ctx, fence, script, timeout, "local baseline script")
		return err
	})
	if !ran {
		if err != nil {
			return "", err
		}
		return "", ErrSuperseded
	}
	return out, err
}

type probeExec struct {
	ports.HostExecPort
	s        *Service
	probeErr error
}

func (p *probeExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	if stdin != nil {
		return p.HostExecPort.Exec(ctx, fence, cmd, stdin)
	}
	if !tools.IsProbeScript(cmd) {
		return p.s.execScript(ctx, fence, cmd, tools.IdentityProbeTimeout, "local probe")
	}
	timeout := tools.ProbeTimeout
	if fence.HostID != hosts.LocalHost {
		timeout = sshExecTimeout
	}
	res, err := p.s.execScript(ctx, fence, cmd+"\n"+baseline.BaselineSh(), timeout, "local probe")
	p.probeErr = err
	return res, err
}
