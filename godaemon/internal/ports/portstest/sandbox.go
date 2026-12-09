package portstest

import (
	"context"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var _ ports.SandboxExecPort = (*FakeSandboxExecPort)(nil)

type FakeSandboxExecPort struct {
	mu     sync.Mutex
	log    *CallLog
	result ports.ExecResult
	err    error
}

func NewFakeSandboxExecPort(log *CallLog) *FakeSandboxExecPort {
	return &FakeSandboxExecPort{log: log}
}

func (s *FakeSandboxExecPort) PortMode() ports.Mode { return ports.ModeReplay }

func (s *FakeSandboxExecPort) SetResult(res ports.ExecResult, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.result, s.err = res, err
}

func (s *FakeSandboxExecPort) ExecSandboxed(ctx context.Context, spec ports.SandboxSpec) (ports.ExecResult, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.ExecResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Record("host_exec", "exec_sandboxed", map[string]any{"root": spec.Root, "command": spec.Command})
	if s.err != nil {
		return ports.ExecResult{}, s.err
	}
	return s.result, nil
}
