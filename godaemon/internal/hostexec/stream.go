package hostexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const streamStderrMax = 64 << 10

var ErrStreamClosed = errors.New("remote stream closed")

type Stream struct {
	cmd    *exec.Cmd
	out    *os.File
	stderr *capBuf
	target string
	reap   time.Duration

	exited  chan struct{}
	waitErr error
	copied  chan struct{}

	mu     sync.Mutex
	cause  error
	killed bool
	eof    bool
	stop   func() bool
	once   sync.Once
	result error
}

func (p *Port) Stream(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (*Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, "stream canceled", err)
	}
	if fence.HostID == LocalHost {
		return nil, ports.NewPortError(ports.PortInvalidInput, "stream needs a remote host, not "+LocalHost)
	}
	entry, err := p.remote(fence)
	if err != nil {
		return nil, err
	}
	target := entry.Cfg.SSH
	cmd := exec.Command(p.cfg.SSHBinary, sshArgv(entry, "/bin/sh -c "+hosts.SHQuote(script))...)
	if err := setupProc(cmd); err != nil {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, "stream: "+err.Error(), err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, ports.NewPortErrorCause(ports.PortFailed, "stream: pipe: "+err.Error(), err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return nil, ports.NewPortErrorCause(ports.PortFailed, "stream: pipe: "+err.Error(), err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW)
		return nil, ports.NewPortErrorCause(ports.PortFailed, "stream: pipe: "+err.Error(), err)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	if err := cmd.Start(); err != nil {
		closeAll(inR, inW, outR, outW, errR, errW)
		return nil, ports.NewPortErrorCause(ports.PortFailed, fmt.Sprintf("spawn ssh %s: %v", target, err), err)
	}
	closeAll(inR, outW, errW)

	s := &Stream{cmd: cmd, out: outR, stderr: &capBuf{limit: streamStderrMax}, target: target, reap: p.cfg.ReapTimeout, exited: make(chan struct{}), copied: make(chan struct{})}
	go func() {
		_, _ = io.Copy(s.stderr, errR)
		_ = errR.Close()
		close(s.copied)
	}()
	go func() {
		s.waitErr = cmd.Wait()
		close(s.exited)
	}()

	wrote := make(chan error, 1)
	go func() {
		var werr error
		if len(stdin) > 0 {
			_, werr = inW.Write(stdin)
		}
		_ = inW.Close()
		wrote <- werr
	}()
	select {
	case werr := <-wrote:
		if werr != nil {
			s.abort(ports.NewPortErrorCause(ports.PortFailed, "write stdin to ssh "+target+": "+werr.Error(), werr))
			_ = s.Close()
			return nil, s.cause
		}
	case <-ctx.Done():
		_ = inW.Close()
		<-wrote
		s.abort(canceled(ctx))
		_ = s.Close()
		return nil, s.cause
	}
	s.mu.Lock()
	s.stop = context.AfterFunc(ctx, func() { s.abort(canceled(ctx)) })
	s.mu.Unlock()
	return s, nil
}

func canceled(ctx context.Context) error {
	verb := "canceled"
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		verb = "timed out"
	}
	return ports.NewPortErrorCause(ports.PortUnavailable, "stream "+verb, ctx.Err())
}

func (s *Stream) abort(cause error) {
	s.mu.Lock()
	if s.cause == nil {
		s.cause = cause
	}
	select {
	case <-s.exited:
	default:
		s.killed = true
		killProc(s.cmd)
	}
	s.mu.Unlock()
	_ = s.out.SetReadDeadline(time.Now())
}

func (s *Stream) Read(b []byte) (int, error) {
	n, err := s.out.Read(b)
	if err == nil {
		return n, nil
	}
	s.mu.Lock()
	cause := s.cause
	s.mu.Unlock()
	if cause != nil {
		return n, cause
	}
	if errors.Is(err, io.EOF) {
		s.mu.Lock()
		s.eof = true
		s.mu.Unlock()
		return n, io.EOF
	}
	return n, ports.NewPortErrorCause(ports.PortFailed, "read ssh "+s.target+": "+err.Error(), err)
}

func (s *Stream) Close() error {
	s.once.Do(func() {
		s.mu.Lock()
		stop := s.stop
		s.mu.Unlock()
		if stop != nil {
			stop()
		}
		s.mu.Lock()
		eof := s.eof
		s.mu.Unlock()
		if eof {
			select {
			case <-s.exited:
			case <-time.After(s.reap):
			}
		}
		s.abort(ErrStreamClosed)
		_ = s.out.Close()
		select {
		case <-s.exited:
		case <-time.After(s.reap):
			s.result = ports.NewPortError(ports.PortFailed, "ssh "+s.target+": process did not exit after kill")
			return
		}
		select {
		case <-s.copied:
		case <-time.After(s.reap):
		}
		s.mu.Lock()
		killed := s.killed
		s.mu.Unlock()
		if !killed {
			s.result = s.exitError()
		}
	})
	return s.result
}

func (s *Stream) exitError() error {
	if s.waitErr == nil {
		return nil
	}
	var ee *exec.ExitError
	if !errors.As(s.waitErr, &ee) {
		return ports.NewPortErrorCause(ports.PortFailed, "ssh "+s.target+": "+s.waitErr.Error(), s.waitErr)
	}
	errBytes, _ := s.stderr.snapshot()
	res := ports.ExecResult{ExitCode: ee.ExitCode(), Stderr: strings.TrimSpace(string(errBytes))}
	if err := sshFailure(res, s.target); err != nil {
		return err
	}
	return ports.NewPortError(ports.PortFailed, fmt.Sprintf("ssh %s failed (exit status: %d): %s", s.target, res.ExitCode, stderrOrNone(res)))
}
