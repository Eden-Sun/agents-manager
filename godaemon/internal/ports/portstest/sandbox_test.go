package portstest

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestFakeSandboxExecPortReturnsConfiguredResult(t *testing.T) {
	s := NewFakeSandboxExecPort(NewCallLog())
	if s.PortMode() != ports.ModeReplay {
		t.Fatalf("mode = %v", s.PortMode())
	}
	s.SetResult(ports.ExecResult{Stdout: "ok\n", ExitCode: 2}, nil)
	res, err := s.ExecSandboxed(context.Background(), ports.SandboxSpec{Root: "/w", Command: "echo ok"})
	if err != nil || res.Stdout != "ok\n" || res.ExitCode != 2 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	boom := errors.New("boom")
	s.SetResult(ports.ExecResult{}, boom)
	if _, err := s.ExecSandboxed(context.Background(), ports.SandboxSpec{}); !errors.Is(err, boom) {
		t.Fatalf("err = %v; want boom", err)
	}
}
