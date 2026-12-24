package main

import (
	"context"
	"errors"

	apireleasetriage "github.com/Eden-Sun/agents-manager/godaemon/internal/api/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
)

type releaseTriageWiring struct {
	svc *releasetriage.Service
}

func (c *core) triageGap() string {
	switch {
	case c.ai.http == nil || c.ai.http.PortMode() != ports.ModeLive || c.rt.HostExec.PortMode() != ports.ModeLive:
		return "paid analysis needs live HTTP and host exec ports"
	}
	return ""
}

func wireReleaseTriage(c *core) error {
	svc := releasetriage.New(releasetriage.Options{
		Store:  c.store,
		Config: c.hosts.cfg.Get,
		Gh:     releasetriage.HostExecGh{Exec: c.rt.HostExec, Fence: c.localFence},
		Emit:   c.apiEmit,
		Judge:  triageIssueHint{c},
		Gap:    c.triageGap,
	})
	c.triage = releaseTriageWiring{svc: svc}
	apireleasetriage.Configure(svc)
	c.onShutdown = append(c.onShutdown, apireleasetriage.Reset)
	return nil
}

func (c *core) localFence(ctx context.Context) (ports.HostFence, error) {
	if c.hosts.auth == nil {
		return ports.HostFence{}, errors.New("host authority not wired")
	}
	fence, err := c.hosts.auth.Fence(ctx, hosts.LocalHost)
	if err != nil {
		return ports.HostFence{}, err
	}
	if fence == nil {
		return ports.HostFence{}, errors.New("local host is not connected")
	}
	return *fence, nil
}
