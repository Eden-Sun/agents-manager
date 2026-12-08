package portstest

import (
	"context"
	"io"
	"slices"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StdioScript struct {
	SpawnErr error
	Replies  [][]string
	Exit     bool
}

type FakeStdioSpawner struct {
	mu      sync.Mutex
	log     *CallLog
	scripts []StdioScript
	procs   []*FakeStdioProcess
}

var _ ports.StdioSpawner = (*FakeStdioSpawner)(nil)

func NewFakeStdioSpawner(log *CallLog) *FakeStdioSpawner { return &FakeStdioSpawner{log: log} }

func (f *FakeStdioSpawner) PortMode() ports.Mode { return ports.ModeReplay }

func (f *FakeStdioSpawner) Script(s StdioScript) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scripts = append(f.scripts, s)
}

func (f *FakeStdioSpawner) Processes() []*FakeStdioProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.procs)
}

func (f *FakeStdioSpawner) Spawn(ctx context.Context, spec ports.StdioSpec) (ports.StdioProcess, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log.Record("stdio", "spawn", map[string]any{"program": spec.Program, "args": spec.Args, "env": spec.Env})
	if len(f.scripts) == 0 {
		return nil, ports.NewPortError(ports.PortUnavailable, "no stdio script left for "+spec.Program)
	}
	s := f.scripts[0]
	f.scripts = f.scripts[1:]
	if s.SpawnErr != nil {
		return nil, s.SpawnErr
	}
	p := &FakeStdioProcess{Spec: spec, log: f.log, script: s, wake: make(chan struct{})}
	p.exited = s.Exit && len(s.Replies) == 0
	f.procs = append(f.procs, p)
	return p, nil
}

type FakeStdioProcess struct {
	Spec ports.StdioSpec

	mu      sync.Mutex
	log     *CallLog
	script  StdioScript
	written []string
	pending []string
	exited  bool
	closed  bool
	wake    chan struct{}
}

func (p *FakeStdioProcess) Written() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.written)
}

func (p *FakeStdioProcess) Closed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *FakeStdioProcess) signal() {
	close(p.wake)
	p.wake = make(chan struct{})
}

func (p *FakeStdioProcess) WriteLine(ctx context.Context, line []byte) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log.Record("stdio", "write_line", map[string]any{"line": string(line)})
	if p.closed || p.exited {
		return ports.NewPortError(ports.PortFailed, "write stdin: broken pipe")
	}
	i := len(p.written)
	p.written = append(p.written, string(line))
	if i < len(p.script.Replies) {
		p.pending = append(p.pending, p.script.Replies[i]...)
	}
	p.exited = p.script.Exit && i+1 >= len(p.script.Replies)
	p.signal()
	return nil
}

func (p *FakeStdioProcess) ReadLine(ctx context.Context) ([]byte, error) {
	for {
		p.mu.Lock()
		switch {
		case p.closed:
			p.mu.Unlock()
			return nil, io.EOF
		case len(p.pending) > 0:
			line := p.pending[0]
			p.pending = p.pending[1:]
			p.mu.Unlock()
			return []byte(line), nil
		case p.exited:
			p.mu.Unlock()
			return nil, io.EOF
		}
		wake := p.wake
		p.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, ctxErr(ctx)
		}
	}
}

func (p *FakeStdioProcess) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		p.signal()
	}
	return nil
}
