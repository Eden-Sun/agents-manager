//go:build unix

package tools

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type shellPort struct {
	mu     sync.Mutex
	calls  []string
	writes int
}

func (p *shellPort) PortMode() ports.Mode { return ports.ModeLive }

func (p *shellPort) Exec(ctx context.Context, _ ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	p.mu.Lock()
	p.calls = append(p.calls, cmd)
	if stdin != nil {
		p.writes++
	}
	p.mu.Unlock()
	var c *exec.Cmd
	if stdin == nil {
		c = exec.CommandContext(ctx, "/bin/sh", "-s")
		c.Stdin = bytes.NewReader([]byte(cmd))
	} else {
		c = exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
		c.Stdin = bytes.NewReader(stdin)
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = 2 * time.Second
	var out, errOut bytes.Buffer
	c.Stdout = &out
	c.Stderr = &errOut
	err := c.Run()
	if ctx.Err() != nil {
		return ports.ExecResult{}, ctx.Err()
	}
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		return ports.ExecResult{}, err
	}
	return ports.ExecResult{Stdout: out.String(), Stderr: errOut.String(), ExitCode: code}, nil
}

func (p *shellPort) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return errors.New("not used")
}

func (p *shellPort) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

func (p *shellPort) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *shellPort) writeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.writes
}

type refusingPort struct {
	shellPort
}

func (p *refusingPort) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	return ports.ExecResult{}, errors.New("ssh refused")
}
