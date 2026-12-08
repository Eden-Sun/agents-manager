package hostexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type capBuf struct {
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	n := len(p)
	room := c.limit - int64(c.buf.Len())
	if room < 0 {
		room = 0
	}
	if int64(len(p)) > room {
		p = p[:room]
		c.truncated = true
	}
	c.buf.Write(p)
	return n, nil
}

func (p *Port) run(ctx context.Context, what, name string, argv []string, stdin []byte, limit int64, budget time.Duration) (ports.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortUnavailable, what+" canceled", err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	cmd := exec.Command(name, argv...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	stdout := &capBuf{limit: limit}
	stderr := &capBuf{limit: limit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := setupProc(cmd); err != nil {
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	if err := cmd.Start(); err != nil {
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortFailed, fmt.Sprintf("%s: start %s: %v", what, name, err), err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return finish(what, err, stdout, stderr)
	case <-ctx.Done():
		killProc(cmd)
		<-done
		cause := ctx.Err()
		if errors.Is(cause, context.DeadlineExceeded) {
			return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortUnavailable, what+" timed out", cause)
		}
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortUnavailable, what+" canceled", cause)
	}
}

func finish(what string, waitErr error, stdout, stderr *capBuf) (ports.ExecResult, error) {
	res := ports.ExecResult{
		Stdout:          stdout.buf.String(),
		Stderr:          strings.TrimSpace(stderr.buf.String()),
		StdoutTruncated: stdout.truncated,
		StderrTruncated: stderr.truncated,
	}
	if waitErr == nil {
		return res, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortFailed, what+": "+waitErr.Error(), waitErr)
}
