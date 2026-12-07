package remotecargo

import (
	"bytes"
	"io"
	"strings"
	"sync"
)

type fakeStdin struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed chan struct{}
	once   sync.Once
}

func (s *fakeStdin) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *fakeStdin) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *fakeStdin) written() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

type fakeProc struct {
	stdin      *fakeStdin
	stdoutR    *io.PipeReader
	stdoutW    *io.PipeWriter
	stderr     io.Reader
	code       int
	waitStdin  bool
	hang       bool
	killed     chan struct{}
	killOnce   sync.Once
	mu         sync.Mutex
	killCalled bool
}

func (p *fakeProc) Stdin() io.WriteCloser { return p.stdin }
func (p *fakeProc) Stdout() io.Reader     { return p.stdoutR }
func (p *fakeProc) Stderr() io.Reader     { return p.stderr }

func (p *fakeProc) Wait() (int, error) {
	if p.hang {
		<-p.killed
		return -1, nil
	}
	if p.waitStdin {
		select {
		case <-p.stdin.closed:
		case <-p.killed:
			return -1, nil
		}
	}
	select {
	case <-p.killed:
		return -1, nil
	default:
	}
	return p.code, nil
}

func (p *fakeProc) Kill() {
	p.mu.Lock()
	p.killCalled = true
	p.mu.Unlock()
	p.killOnce.Do(func() {
		close(p.killed)
		_ = p.stdoutW.Close()
	})
}

func (p *fakeProc) wasKilled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killCalled
}

type fakeStarter struct {
	stdout  string
	stderr  string
	code    int
	stdinOK bool
	last    command
	proc    *fakeProc
	fail    error
	hang    bool
}

func (f *fakeStarter) Start(c command) (process, error) {
	f.last = c
	if f.fail != nil {
		return nil, f.fail
	}
	pr, pw := io.Pipe()
	hang := f.hang
	go func() {
		_, _ = io.Copy(pw, strings.NewReader(f.stdout))
		if !hang {
			_ = pw.Close()
		}
	}()
	p := &fakeProc{
		stdin:     &fakeStdin{closed: make(chan struct{})},
		stdoutR:   pr,
		stdoutW:   pw,
		stderr:    strings.NewReader(f.stderr),
		code:      f.code,
		waitStdin: f.stdinOK,
		hang:      hang,
		killed:    make(chan struct{}),
	}
	f.proc = p
	return p, nil
}
