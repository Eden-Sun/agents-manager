package hostexec

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	LocalHost        = "local"
	defaultSSHBinary = "ssh"
	defaultTimeout   = 30 * time.Second
	defaultPutWait   = 120 * time.Second
	defaultMaxOutput = 8 << 20
	sshConnectSecs   = 15
	sshDefaultPort   = 22
	notFoundExit     = 44
	sshTransportExit = 255
)

type Config struct {
	Local          ports.LocalFS
	Resolve        func(host ports.HostID) (hosts.HostCfg, bool)
	SSHBinary      string
	DefaultTimeout time.Duration
	PutTimeout     time.Duration
	MaxOutput      int64
}

type Port struct {
	cfg Config
}

var _ ports.HostExecPort = (*Port)(nil)

func New(cfg Config) *Port {
	if cfg.SSHBinary == "" {
		cfg.SSHBinary = defaultSSHBinary
	}
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = defaultTimeout
	}
	if cfg.PutTimeout <= 0 {
		cfg.PutTimeout = defaultPutWait
	}
	if cfg.MaxOutput <= 0 {
		cfg.MaxOutput = defaultMaxOutput
	}
	return &Port{cfg: cfg}
}

func (p *Port) PortMode() ports.Mode { return ports.ModeLive }

func (p *Port) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	if fence.HostID == LocalHost {
		return p.run(ctx, "exec", "/bin/sh", []string{"-c", cmd}, stdin, p.cfg.MaxOutput, p.cfg.DefaultTimeout)
	}
	argv, target, err := p.sshArgv(fence.HostID, "/bin/sh -c "+hosts.SHQuote(cmd))
	if err != nil {
		return ports.ExecResult{}, err
	}
	res, err := p.run(ctx, "exec", p.cfg.SSHBinary, argv, stdin, p.cfg.MaxOutput, p.cfg.DefaultTimeout)
	if err != nil {
		return res, err
	}
	return res, sshFailure(res, target)
}

func (p *Port) WritePrivateFile(ctx context.Context, fence ports.HostFence, path string, data []byte, mode fs.FileMode) error {
	perm := mode.Perm() &^ 0o077
	if perm == 0 {
		perm = 0o600
	}
	if fence.HostID == LocalHost {
		if p.cfg.Local == nil {
			return ports.NewPortError(ports.PortUnavailable, "local filesystem port not configured")
		}
		return p.cfg.Local.WriteFileAtomic(ctx, path, data, perm)
	}
	script := "umask 077\n" + hosts.SSHPutScript(path) + "chmod " + strconv.FormatUint(uint64(perm), 8) + " \"$p\" || exit 1\n"
	argv, target, err := p.sshArgv(fence.HostID, "/bin/sh -c "+hosts.SHQuote(script))
	if err != nil {
		return err
	}
	res, err := p.run(ctx, "write "+path, p.cfg.SSHBinary, argv, data, p.cfg.MaxOutput, p.cfg.PutTimeout)
	if err != nil {
		return err
	}
	if err := sshFailure(res, target); err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return ports.NewPortError(ports.PortFailed, fmt.Sprintf("write %s on %s failed (exit %d): %s", path, target, res.ExitCode, stderrOrNone(res)))
	}
	return nil
}

func (p *Port) ReadFile(ctx context.Context, fence ports.HostFence, path string, maxBytes int64) ([]byte, error) {
	if fence.HostID == LocalHost {
		if p.cfg.Local == nil {
			return nil, ports.NewPortError(ports.PortUnavailable, "local filesystem port not configured")
		}
		data, err := p.cfg.Local.ReadFile(ctx, path, maxBytes)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ports.NewPortErrorCause(ports.PortNotFound, path, err)
		}
		return data, err
	}
	reader := "cat -- \"$p\""
	limit := p.cfg.MaxOutput
	if maxBytes > 0 {
		reader = "head -c " + strconv.FormatInt(maxBytes, 10) + " -- \"$p\""
		limit = maxBytes
	}
	script := "p=" + hosts.SHQuote(path) + "\nif [ -f \"$p\" ]; then " + reader + "; else exit " + strconv.Itoa(notFoundExit) + "; fi\n"
	argv, target, err := p.sshArgv(fence.HostID, "/bin/sh -c "+hosts.SHQuote(script))
	if err != nil {
		return nil, err
	}
	res, err := p.run(ctx, "read "+path, p.cfg.SSHBinary, argv, nil, limit, p.cfg.DefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := sshFailure(res, target); err != nil {
		return nil, err
	}
	if res.ExitCode == notFoundExit {
		return nil, ports.NewPortError(ports.PortNotFound, path)
	}
	if res.ExitCode != 0 {
		return nil, ports.NewPortError(ports.PortFailed, fmt.Sprintf("read %s on %s failed (exit %d): %s", path, target, res.ExitCode, stderrOrNone(res)))
	}
	if maxBytes <= 0 && res.StdoutTruncated {
		return nil, ports.NewPortError(ports.PortFailed, fmt.Sprintf("read %s on %s exceeds %d bytes", path, target, limit))
	}
	return []byte(res.Stdout), nil
}

func (p *Port) sshArgv(host ports.HostID, remote string) ([]string, string, error) {
	if p.cfg.Resolve == nil {
		return nil, "", ports.NewPortError(ports.PortUnavailable, "host resolver not configured")
	}
	cfg, ok := p.cfg.Resolve(host)
	if !ok {
		return nil, "", ports.NewPortError(ports.PortNotFound, "unknown host: "+host)
	}
	if cfg.SSH == "" {
		return nil, "", ports.NewPortError(ports.PortInvalidInput, "host "+host+" has no ssh target")
	}
	argv := []string{"-o", "BatchMode=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}
	if cfg.SSHPort != 0 && cfg.SSHPort != sshDefaultPort {
		argv = append(argv, "-p", strconv.Itoa(int(cfg.SSHPort)))
	}
	argv = append(argv, cfg.SSHOpts...)
	argv = append(argv, "-o", "ConnectTimeout="+strconv.Itoa(sshConnectSecs), cfg.SSH, remote)
	return argv, cfg.SSH, nil
}

func sshFailure(res ports.ExecResult, target string) error {
	if res.ExitCode != sshTransportExit {
		return nil
	}
	return ports.NewPortError(ports.PortUnavailable, fmt.Sprintf("ssh to %s failed: %s", target, stderrOrNone(res)))
}

func stderrOrNone(res ports.ExecResult) string {
	if res.Stderr == "" {
		return "no stderr"
	}
	return res.Stderr
}
