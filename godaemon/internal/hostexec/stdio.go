package hostexec

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const maxStdioLine = 32 << 20

type Stdio struct{}

var _ ports.StdioSpawner = Stdio{}

func (Stdio) PortMode() ports.Mode { return ports.ModeLive }

type stdioLine struct {
	data []byte
	err  error
}

type stdioProc struct {
	cmd    *exec.Cmd
	in     *os.File
	out    *os.File
	lines  chan stdioLine
	closed chan struct{}
	once   sync.Once
	wmu    sync.Mutex
	werr   error
}

func (Stdio) Spawn(ctx context.Context, spec ports.StdioSpec) (ports.StdioProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, "spawn canceled", err)
	}
	fail := func(err error) error {
		return ports.NewPortErrorCause(ports.PortUnavailable, "spawn "+spec.Program+": "+err.Error(), err)
	}
	cmd := exec.Command(spec.Program, spec.Args...)
	if err := setupProc(cmd); err != nil {
		return nil, fail(err)
	}
	cmd.Env = os.Environ()
	for k, v := range spec.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, fail(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return nil, fail(err)
	}
	cmd.Stdin, cmd.Stdout = inR, outW
	if err := cmd.Start(); err != nil {
		closeAll(inR, inW, outR, outW)
		return nil, fail(err)
	}
	closeAll(inR, outW)
	p := &stdioProc{cmd: cmd, in: inW, out: outR, lines: make(chan stdioLine), closed: make(chan struct{})}
	go func() {
		defer gosafe.Recover("hostexec.Stdio.Spawn")
		p.read()
	}()
	return p, nil
}

func (p *stdioProc) read() {
	defer close(p.lines)
	r := bufio.NewReader(p.out)
	send := func(l stdioLine) bool {
		select {
		case p.lines <- l:
			return true
		case <-p.closed:
			return false
		}
	}
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxStdioLine {
			send(stdioLine{err: ports.NewPortError(ports.PortFailed, "stdout line too long")})
			return
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err == nil {
			if !send(stdioLine{data: line[:len(line)-1]}) {
				return
			}
			line = nil
			continue
		}
		if len(line) > 0 && !send(stdioLine{data: line}) {
			return
		}
		if !errors.Is(err, io.EOF) {
			send(stdioLine{err: ports.NewPortErrorCause(ports.PortFailed, "read stdout: "+err.Error(), err)})
		}
		return
	}
}

func (p *stdioProc) ReadLine(ctx context.Context) ([]byte, error) {
	select {
	case <-p.closed:
		return nil, io.EOF
	default:
	}
	select {
	case l, ok := <-p.lines:
		if !ok {
			return nil, io.EOF
		}
		return l.data, l.err
	case <-p.closed:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, "read stdout: "+ctx.Err().Error(), ctx.Err())
	}
}

func (p *stdioProc) WriteLine(ctx context.Context, line []byte) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	if p.werr != nil {
		return p.werr
	}
	if err := ctx.Err(); err != nil {
		return ports.NewPortErrorCause(ports.PortUnavailable, "write stdin: "+err.Error(), err)
	}
	fired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = p.in.SetWriteDeadline(time.Now())
		close(fired)
	})
	_, err := p.in.Write(append(append([]byte(nil), line...), '\n'))
	if !stop() {
		<-fired
		_ = p.in.SetWriteDeadline(time.Time{})
	}
	if err != nil {
		if cause := ctx.Err(); cause != nil {
			err = cause
		}
		p.werr = ports.NewPortErrorCause(ports.PortFailed, "write stdin: "+err.Error(), err)
		return p.werr
	}
	return nil
}

func (p *stdioProc) Close() error {
	var err error
	p.once.Do(func() {
		close(p.closed)
		killProc(p.cmd)
		_ = p.in.Close()
		waited := make(chan struct{})
		go func() {
			_ = p.cmd.Wait()
			close(waited)
		}()
		select {
		case <-waited:
		case <-time.After(defaultReap):
			err = ports.NewPortError(ports.PortFailed, "process did not exit after kill")
		}
		_ = p.out.Close()
	})
	return err
}
