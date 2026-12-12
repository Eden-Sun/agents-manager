package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func baselineProbe() string {
	return tools.ProbeSh + "\n" + baseline.BaselineSh()
}

func rewireBaseline(t *testing.T, c *core, auth *hostauth.Manager, exec ports.HostExecPort) {
	t.Helper()
	c.hosts.auth = auth
	c.rt.HostExec = exec
	if _, err := wireHostBaseline(c, auth, c.hosts.tools, c.hosts.cfg); err != nil {
		t.Fatal(err)
	}
}

func TestQuotaDetectWritesHostBaseline(t *testing.T) {
	c := hostsCore(t)
	a, fence, exec, _ := probeFixture(t, "")
	rewireBaseline(t, c, a, exec)
	if err := (&quotaRun{c: c}).detect(context.Background(), fence.HostID); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.hostSvc.baseline.View(fence.HostID); !ok {
		t.Fatal("quota detection left the host baseline empty")
	}
}
