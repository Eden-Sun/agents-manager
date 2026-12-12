package main

import (
	apireleasetriage "github.com/Eden-Sun/agents-manager/godaemon/internal/api/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
)

type releaseTriageWiring struct {
	svc *releasetriage.Service
}

func wireReleaseTriage(c *core) error {
	svc := releasetriage.New(releasetriage.Options{
		Store:  c.store,
		Config: c.hosts.cfg.Get,
		Gh:     releasetriage.HostExecGh{Exec: c.rt.HostExec, Fence: ports.HostFence{HostID: hosts.LocalHost}},
		Emit:   c.apiEmit,
		Judge:  triageIssueHint{c},
	})
	c.triage = releaseTriageWiring{svc: svc}
	apireleasetriage.Configure(svc)
	c.onShutdown = append(c.onShutdown, apireleasetriage.Reset)
	return nil
}
