package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildremote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func wireBuildRemote(c *core) error {
	err := buildremote.Configure(buildremote.Runtime{
		Config: c.hosts.cfg, Files: c.rt.LocalFS, DataDir: c.rt.RuntimeMeta.DataDir(), LocalExec: c.execOnDaemonHost,
	})
	if err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, buildremote.Reset)
	return nil
}

func (c *core) execOnDaemonHost(ctx context.Context, line string, stdin []byte) (ports.ExecResult, error) {
	fence, err := c.hosts.auth.Fence(ctx, hosts.LocalHost)
	if err != nil {
		return ports.ExecResult{}, err
	}
	if fence == nil {
		return ports.ExecResult{}, upstreamText("local host is not available")
	}
	return c.rt.HostExec.Exec(ctx, *fence, line, stdin)
}
