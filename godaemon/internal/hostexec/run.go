package hostexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type runSpec struct {
	what   string
	name   string
	argv   []string
	stdin  []byte
	limit  int64
	budget time.Duration
}

type capBuf struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	room := c.limit - int64(c.buf.Len())
	if room < 0 {
		room = 0
	}
	if int64(n) > room {
		p = p[:room]
		c.truncated = true
	}
	c.buf.Write(p)
	return n, nil
}

func (c *capBuf) snapshot() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.buf.Bytes()...), c.truncated
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

func (p *Port) run(ctx context.Context, s runSpec) (ports.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortUnavailable, s.what+" canceled", err)
	}
	budget := s.budget
	if d, ok := ports.ExecBudget(ctx); ok {
		budget = d
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	cmd := exec.Command(s.name, s.argv...)
	if err := setupProc(cmd); err != nil {
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortUnavailable, s.what+": "+err.Error(), err)
	}
	if !canObserveProcExit {
		return ports.ExecResult{}, ports.NewPortError(ports.PortUnavailable, s.what+": process exit observation unsupported")
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortFailed, s.what+": pipe: "+err.Error(), err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(outR, outW)
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortFailed, s.what+": pipe: "+err.Error(), err)
	}
	var inR, inW *os.File
	if s.stdin != nil {
		inR, inW, err = os.Pipe()
		if err != nil {
			closeAll(outR, outW, errR, errW)
			return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortFailed, s.what+": pipe: "+err.Error(), err)
		}
		cmd.Stdin = inR
	}
	cmd.Stdout = outW
	cmd.Stderr = errW
	if err := cmd.Start(); err != nil {
		closeAll(outR, outW, errR, errW, inR, inW)
		return ports.ExecResult{}, ports.NewPortErrorCause(ports.PortFailed, fmt.Sprintf("%s: start %s: %v", s.what, s.name, err), err)
	}
	closeAll(outW, errW, inR)

	outBuf := &capBuf{limit: s.limit}
	errBuf := &capBuf{limit: s.limit}
	copied := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(outBuf, outR)
		copied <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(errBuf, errR)
		copied <- struct{}{}
	}()
	stdinDone := make(chan error, 1)
	if inW != nil {
		go func() {
			_, werr := inW.Write(s.stdin)
			_ = inW.Close()
			stdinDone <- werr
		}()
	} else {
		stdinDone <- nil
	}

	pid := cmd.Process.Pid
	exitCh := make(chan error, 1)
	reap := make(chan struct{})
	waitCh := make(chan error, 1)
	go func() {
		_, err := procExited(pid, true)
		exitCh <- err
		<-reap
		waitCh <- cmd.Wait()
	}()
	var exitErr, waitErr, stdinErr error
	exited, pendingCopies, stdinPending := false, 2, true
	timedOut, reapStuck := false, false
	for !timedOut && exitErr == nil && (!exited || pendingCopies > 0 || stdinPending) {
		select {
		case exitErr = <-exitCh:
			exited = true
		case <-copied:
			pendingCopies--
		case stdinErr = <-stdinDone:
			stdinPending = false
		case <-ctx.Done():
			timedOut = true
		}
	}

	if timedOut && !exited {
		exited, exitErr = procExited(pid, false)
	}
	if grace, ok := ports.ExecTermGrace(ctx); ok && timedOut && !exited && exitErr == nil {
		signalGroup(pid, syscall.SIGTERM)
		deadline := time.After(grace)
	termed:
		for exitErr == nil && (!exited || pendingCopies > 0) {
			leader := exitCh
			if exited {
				leader = nil
			}
			select {
			case exitErr = <-leader:
				exited = true
			case <-copied:
				pendingCopies--
			case <-deadline:
				break termed
			}
		}
	}
	stopping := timedOut || exitErr != nil
	if stopping {
		if exitErr == nil {
			signalGroup(pid, syscall.SIGKILL)
		} else if !errors.Is(exitErr, syscall.ECHILD) {
			_ = cmd.Process.Kill()
		}
	}
	close(reap)
	select {
	case waitErr = <-waitCh:
	case <-time.After(p.cfg.ReapTimeout):
		reapStuck = true
	}
	if stopping {
		drain := time.NewTimer(p.cfg.DrainTimeout)
		defer drain.Stop()
		for pendingCopies > 0 || stdinPending {
			select {
			case <-copied:
				pendingCopies--
			case stdinErr = <-stdinDone:
				stdinPending = false
			case <-drain.C:
				closeAll(outR, errR, inW)
			}
		}
	}
	closeAll(outR, errR, inW)

	outBytes, outTrunc := outBuf.snapshot()
	errBytes, errTrunc := errBuf.snapshot()
	res := ports.ExecResult{
		Stdout:          string(outBytes),
		Stderr:          strings.TrimSpace(string(errBytes)),
		StdoutTruncated: outTrunc,
		StderrTruncated: errTrunc,
	}
	if exitErr != nil {
		return res, ports.NewPortErrorCause(ports.PortFailed, s.what+": observe process exit: "+exitErr.Error(), exitErr)
	}
	if timedOut {
		verb := "canceled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			verb = "timed out"
		}
		if reapStuck {
			return res, ports.NewPortErrorCause(ports.PortFailed, s.what+" "+verb+": process did not exit after kill", ctx.Err())
		}
		return res, ports.NewPortErrorCause(ports.PortUnavailable, s.what+" "+verb, ctx.Err())
	}
	if reapStuck {
		return res, ports.NewPortError(ports.PortFailed, s.what+": process did not finish reaping")
	}
	if waitErr != nil {
		var ee *exec.ExitError
		if !errors.As(waitErr, &ee) {
			return res, ports.NewPortErrorCause(ports.PortFailed, s.what+": "+waitErr.Error(), waitErr)
		}
		res.ExitCode = ee.ExitCode()
	}
	if res.ExitCode == 0 && stdinErr != nil {
		return res, ports.NewPortErrorCause(ports.PortFailed, s.what+": stdin not fully written: "+stdinErr.Error(), stdinErr)
	}
	return res, nil
}
