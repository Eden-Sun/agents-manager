package cliupdate

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type outputLimitExec struct {
	ports.HostExecPort
	sawLimit bool
	limit    int64
}

func (e *outputLimitExec) Exec(ctx context.Context, _ ports.HostFence, _ string, _ []byte) (ports.ExecResult, error) {
	e.limit, e.sawLimit = ports.ExecOutputLimit(ctx)
	return ports.ExecResult{Stdout: "ok"}, nil
}

func TestRealRunKeepsExecOutputCap(t *testing.T) {
	exec := &outputLimitExec{}
	real := &Real{exec: exec}
	fence := ports.HostFence{HostID: hosts.LocalHost, Generation: 1, Ticket: 1}
	if _, err := real.run(context.Background(), fence, "true", time.Second); err != nil {
		t.Fatalf("run: %v", err)
	}
	if exec.sawLimit {
		t.Fatalf("cliupdate.Real.run lifted exec output limit to %d", exec.limit)
	}
}
