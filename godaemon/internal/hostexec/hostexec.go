package hostexec

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"strings"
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
	defaultDrain     = time.Second
	defaultReap      = 5 * time.Second
	sshConnectSecs   = 15
	sshDefaultPort   = 22
	notFoundExit     = 44
	notRegularExit   = 45
	sshTransportExit = 255
)

type HostEntry struct {
	Cfg        hosts.HostCfg
	Generation uint64
}

type Config struct {
	Local           ports.LocalFS
	LocalGeneration uint64
	Resolve         func(host ports.HostID) (HostEntry, bool)
	SSHBinary       string
	DefaultTimeout  time.Duration
	PutTimeout      time.Duration
	MaxOutput       int64
	DrainTimeout    time.Duration
	ReapTimeout     time.Duration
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
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = defaultDrain
	}
	if cfg.ReapTimeout <= 0 {
		cfg.ReapTimeout = defaultReap
	}
	return &Port{cfg: cfg}
}

func (p *Port) PortMode() ports.Mode { return ports.ModeLive }

func (p *Port) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	limit := p.cfg.MaxOutput
	if n, ok := ports.ExecOutputLimit(ctx); ok {
		limit = n
	}
	if fence.HostID == LocalHost {
		if err := p.checkLocalFence(fence); err != nil {
			return ports.ExecResult{}, err
		}
		return p.run(ctx, runSpec{what: "exec", name: "/bin/sh", argv: []string{"-c", cmd}, stdin: stdin, limit: limit, budget: p.cfg.DefaultTimeout})
	}
	entry, err := p.remote(fence)
	if err != nil {
		return ports.ExecResult{}, err
	}
	spec := runSpec{what: "exec", name: p.cfg.SSHBinary, limit: limit, budget: p.cfg.DefaultTimeout}
	if stdin == nil {
		spec.argv = sshArgv(entry, "/bin/sh", "-s")
		spec.stdin = []byte(cmd)
	} else {
		spec.argv = sshArgv(entry, "/bin/sh -c "+hosts.SHQuote(cmd))
		spec.stdin = stdin
	}
	res, err := p.run(ctx, spec)
	if err != nil {
		return res, err
	}
	return res, sshFailure(res, entry.Cfg.SSH)
}

func (p *Port) WritePrivateFile(ctx context.Context, fence ports.HostFence, path string, data []byte, mode fs.FileMode) error {
	perm := mode.Perm() &^ 0o077
	if perm == 0 {
		perm = 0o600
	}
	if fence.HostID == LocalHost {
		if err := p.checkLocalFence(fence); err != nil {
			return err
		}
		return p.writeLocalPrivate(ctx, path, data, perm)
	}
	if !isAbsRemote(path) {
		return ports.NewPortError(ports.PortInvalidInput, "private write needs an absolute path: "+path)
	}
	entry, err := p.remote(fence)
	if err != nil {
		return err
	}
	script, err := privateWriteScript(path, perm)
	if err != nil {
		return err
	}
	res, err := p.run(ctx, runSpec{what: "write " + path, name: p.cfg.SSHBinary, argv: sshArgv(entry, "/bin/sh -c "+hosts.SHQuote(script)), stdin: data, limit: p.cfg.MaxOutput, budget: p.cfg.PutTimeout})
	if err != nil {
		return err
	}
	if err := sshFailure(res, entry.Cfg.SSH); err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return ports.NewPortError(ports.PortFailed, fmt.Sprintf("write %s on %s failed (exit %d): %s", path, entry.Cfg.SSH, res.ExitCode, stderrOrNone(res)))
	}
	return nil
}

func (p *Port) writeLocalPrivate(ctx context.Context, path string, data []byte, perm fs.FileMode) error {
	if p.cfg.Local == nil {
		return ports.NewPortError(ports.PortUnavailable, "local filesystem port not configured")
	}
	if !filepath.IsAbs(path) {
		return ports.NewPortError(ports.PortInvalidInput, "private write needs an absolute path: "+path)
	}
	st, err := p.cfg.Local.Lstat(ctx, path)
	switch {
	case err == nil && !st.Mode().IsRegular():
		return ports.NewPortError(ports.PortInvalidInput, "refusing to replace non-regular file: "+path)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return p.cfg.Local.WriteFileAtomic(ctx, path, data, perm)
}

func (p *Port) ReadFile(ctx context.Context, fence ports.HostFence, path string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 || maxBytes > p.cfg.MaxOutput {
		return nil, ports.NewPortError(ports.PortInvalidInput, fmt.Sprintf("ReadFile needs 0 < maxBytes <= %d", p.cfg.MaxOutput))
	}
	if fence.HostID == LocalHost {
		if err := p.checkLocalFence(fence); err != nil {
			return nil, err
		}
		if p.cfg.Local == nil {
			return nil, ports.NewPortError(ports.PortUnavailable, "local filesystem port not configured")
		}
		data, err := p.cfg.Local.ReadFile(ctx, path, maxBytes)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ports.NewPortErrorCause(ports.PortNotFound, path, err)
		}
		return data, err
	}
	entry, err := p.remote(fence)
	if err != nil {
		return nil, err
	}
	script := "p=" + hosts.SHQuote(path) + "\n" +
		"[ -e \"$p\" ] || exit " + strconv.Itoa(notFoundExit) + "\n" +
		"[ -f \"$p\" ] || exit " + strconv.Itoa(notRegularExit) + "\n" +
		"head -c " + strconv.FormatInt(maxBytes, 10) + " -- \"$p\"\n"
	res, err := p.run(ctx, runSpec{what: "read " + path, name: p.cfg.SSHBinary, argv: sshArgv(entry, "/bin/sh -c "+hosts.SHQuote(script)), limit: maxBytes, budget: p.cfg.DefaultTimeout})
	if err != nil {
		return nil, err
	}
	if err := sshFailure(res, entry.Cfg.SSH); err != nil {
		return nil, err
	}
	switch res.ExitCode {
	case 0:
		return []byte(res.Stdout), nil
	case notFoundExit:
		return nil, ports.NewPortError(ports.PortNotFound, path)
	case notRegularExit:
		return nil, ports.NewPortError(ports.PortInvalidInput, "not a regular file: "+path)
	}
	return nil, ports.NewPortError(ports.PortFailed, fmt.Sprintf("read %s on %s failed (exit %d): %s", path, entry.Cfg.SSH, res.ExitCode, stderrOrNone(res)))
}

func (p *Port) checkLocalFence(fence ports.HostFence) error {
	if fence.Generation != p.cfg.LocalGeneration {
		return ports.NewPortError(ports.PortConflict, fmt.Sprintf("stale host fence for %s: generation %d, current %d", LocalHost, fence.Generation, p.cfg.LocalGeneration))
	}
	return nil
}

func (p *Port) remote(fence ports.HostFence) (HostEntry, error) {
	if p.cfg.Resolve == nil {
		return HostEntry{}, ports.NewPortError(ports.PortUnavailable, "host resolver not configured")
	}
	entry, ok := p.cfg.Resolve(fence.HostID)
	if !ok {
		return HostEntry{}, ports.NewPortError(ports.PortNotFound, "unknown host: "+fence.HostID)
	}
	if fence.Generation != entry.Generation {
		return HostEntry{}, ports.NewPortError(ports.PortConflict, fmt.Sprintf("stale host fence for %s: generation %d, current %d", fence.HostID, fence.Generation, entry.Generation))
	}
	if why := hosts.SSHTargetProblem(entry.Cfg.SSH); why != "" {
		return HostEntry{}, ports.NewPortError(ports.PortInvalidInput, "host "+fence.HostID+": "+why)
	}
	if why := hosts.SSHOptsProblem(entry.Cfg.SSHOpts); why != "" {
		return HostEntry{}, ports.NewPortError(ports.PortInvalidInput, "host "+fence.HostID+": "+why)
	}
	return entry, nil
}

func sshArgv(entry HostEntry, remote ...string) []string {
	argv := []string{"-o", "BatchMode=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}
	if entry.Cfg.SSHPort != 0 && entry.Cfg.SSHPort != sshDefaultPort {
		argv = append(argv, "-p", strconv.Itoa(int(entry.Cfg.SSHPort)))
	}
	argv = append(argv, entry.Cfg.SSHOpts...)
	argv = append(argv, "-o", "ConnectTimeout="+strconv.Itoa(sshConnectSecs), entry.Cfg.SSH)
	return append(argv, remote...)
}

func privateWriteScript(p string, perm fs.FileMode) (string, error) {
	if strings.ContainsAny(p, "\r\n\x00") {
		return "", ports.NewPortError(ports.PortInvalidInput, "private write path contains a control character")
	}
	dir := path.Dir(p)
	return "umask 077\n" +
		"p=" + hosts.SHQuote(p) + "\n" +
		"d=" + hosts.SHQuote(dir) + "\n" +
		"[ ! -L \"$p\" ] || { echo \"refusing: $p is a symlink\" >&2; exit 1; }\n" +
		"[ ! -e \"$p\" ] || [ -f \"$p\" ] || { echo \"refusing: $p is not a regular file\" >&2; exit 1; }\n" +
		"[ ! -L \"$d\" ] || { echo \"refusing: $d is a symlink\" >&2; exit 1; }\n" +
		"mkdir -p \"$d\" || exit 1\n" +
		"[ -d \"$d\" ] || { echo \"refusing: $d is not a directory\" >&2; exit 1; }\n" +
		"set -C\n" +
		"t=\"$d/.am-put.$$\"\n" +
		": > \"$t\" || { echo \"refusing: $t already exists\" >&2; exit 1; }\n" +
		"cat >| \"$t\" && chmod " + strconv.FormatUint(uint64(perm), 8) + " \"$t\" && mv -f \"$t\" \"$p\" || { rm -f \"$t\"; exit 1; }\n", nil
}

func isAbsRemote(p string) bool {
	return strings.HasPrefix(p, "/")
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
