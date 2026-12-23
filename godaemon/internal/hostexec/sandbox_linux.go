//go:build linux

package hostexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"golang.org/x/sys/unix"
)

const bwrapPath = "/usr/bin/bwrap"

var networkEtc = []string{
	"/etc/hosts", "/etc/nsswitch.conf", "/etc/host.conf", "/etc/gai.conf",
	"/etc/ssl", "/etc/ca-certificates", "/etc/passwd", "/etc/group",
}

type sandboxCap struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	limit  int
	over   bool
	notify chan<- struct{}
}

func (c *sandboxCap) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len()+len(p) > c.limit {
		if !c.over {
			c.over = true
			select {
			case c.notify <- struct{}{}:
			default:
			}
		}
		return len(p), nil
	}
	c.buf.Write(p)
	return len(p), nil
}

func (c *sandboxCap) snapshot() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.buf.Bytes()...), c.over
}

func sandboxArgs(expected, command string, netw *sandboxNet) []string {
	args := append([]string{"--unshare-all", "--die-with-parent", "--new-session", "--clearenv"}, netw.bwrapArgs()...)
	for _, path := range []string{"/usr", "/bin", "/lib", "/lib64"} {
		if _, err := os.Stat(path); err == nil {
			args = append(args, "--ro-bind", path, path)
		}
	}
	for _, path := range networkEtc {
		args = append(args, "--ro-bind-try", path, path)
	}
	check := `test "$(/usr/bin/stat -Lc '%d:%i' /workspace)" = "$1" || exit 125; exec 3<&- 5>&- 6<&-; exec /bin/bash --noprofile --norc -c "$2"`
	return append(args,
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--bind-fd", "3", "/workspace",
		"--chdir", "/workspace",
		"--setenv", "PATH", "/usr/bin:/bin",
		"--setenv", "HOME", "/tmp",
		"--setenv", "LANG", "C.UTF-8",
		"--", "/bin/bash", "--noprofile", "--norc", "-c",
		check, "sandbox-check", expected, command,
	)
}

func (p *Port) ExecSandboxed(ctx context.Context, spec ports.SandboxSpec) (ports.ExecResult, error) {
	if err := spec.Validate(); err != nil {
		return ports.ExecResult{}, err
	}
	if spec.Workspace == nil {
		return ports.ExecResult{}, ports.NewPortError(ports.PortInvalidInput, "worktree descriptor unavailable")
	}
	if st, err := os.Stat(bwrapPath); err != nil || !st.Mode().IsRegular() {
		return ports.ExecResult{}, ports.NewPortError(ports.PortUnavailable, "bash isolation unavailable")
	}
	var meta unix.Stat_t
	if err := unix.Fstat(int(spec.Workspace.Fd()), &meta); err != nil {
		return ports.ExecResult{}, ports.NewPortError(ports.PortUnavailable, "worktree metadata failed")
	}
	expected := fmt.Sprintf("%d:%d", meta.Dev, meta.Ino)
	if err := unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortUnavailable, "close_range: "+err.Error(), err)
	}

	runCtx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()

	outR, outW, err := os.Pipe()
	if err != nil {
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortFailed, "pipe: "+err.Error(), err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(outR, outW)
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortFailed, "pipe: "+err.Error(), err)
	}
	netw := newSandboxNet()
	defer netw.stop()
	cmd := exec.Command(bwrapPath, sandboxArgs(expected, spec.Command, netw)...)
	cmd.Dir = spec.Root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	cmd.ExtraFiles = append([]*os.File{spec.Workspace}, netw.childFiles()...)
	cmd.Stdout = outW
	cmd.Stderr = errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = cmd.Start()
	netw.started()
	if err != nil {
		closeAll(outR, outW, errR, errW)
		return ports.ExecResult{}, ports.NewPortError(ports.PortUnavailable, "isolated command could not start")
	}
	closeAll(outW, errW)
	netw.open(runCtx)

	overflow := make(chan struct{}, 1)
	outBuf := &sandboxCap{limit: spec.OutputBytes / 2, notify: overflow}
	errBuf := &sandboxCap{limit: spec.OutputBytes - spec.OutputBytes/2, notify: overflow}
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); _, _ = io.Copy(outBuf, outR) }()
	go func() { defer readers.Done(); _, _ = io.Copy(errBuf, errR) }()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var waitErr error
	exited := false
	select {
	case waitErr = <-waitCh:
		exited = true
	case <-runCtx.Done():
	case <-overflow:
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if !exited {
		waitErr = <-waitCh
	}
	drained := make(chan struct{})
	go func() { readers.Wait(); close(drained) }()
	drain := time.NewTimer(p.cfg.DrainTimeout)
	select {
	case <-drained:
	case <-drain.C:
		closeAll(outR, errR)
		<-drained
	}
	drain.Stop()
	closeAll(outR, errR)

	outBytes, outOver := outBuf.snapshot()
	errBytes, errOver := errBuf.snapshot()
	res := ports.ExecResult{
		Stdout:          string(outBytes),
		Stderr:          string(errBytes),
		StdoutTruncated: outOver,
		StderrTruncated: errOver,
	}
	if outOver || errOver {
		return res, ports.NewPortError(ports.PortFailed, "command output limit exceeded")
	}
	if !exited {
		if errors.Is(ctx.Err(), context.Canceled) {
			return res, ports.NewPortErrorCause(ports.PortUnavailable, "cancelled", ctx.Err())
		}
		return res, ports.NewPortErrorCause(ports.PortUnavailable, "command timed out", context.DeadlineExceeded)
	}
	if waitErr != nil {
		var ee *exec.ExitError
		if !errors.As(waitErr, &ee) {
			return res, ports.NewPortError(ports.PortFailed, "command exit observation failed")
		}
		res.ExitCode = ee.ExitCode()
	}
	return res, nil
}
