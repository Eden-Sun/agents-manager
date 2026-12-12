package main

import (
	"context"

	apimisc "github.com/Eden-Sun/agents-manager/godaemon/internal/api/misc"
)

func (c *core) remoteShell(ctx context.Context, host, script string) (string, bool, error) {
	if c.events.in.HostFence == nil {
		return "", true, apiPortMissing("events.in.HostFence")
	}
	fence, ok := c.events.in.HostFence(ctx, host)
	if !ok {
		return "", false, nil
	}
	res, err := c.hostExec(ctx, fence, script)
	return res.Stdout, true, err
}

func (c *core) serveRemoteDirs() {
	apimisc.SetRemoteShell(c.remoteShell)
	c.onShutdown = append(c.onShutdown, func() { apimisc.SetRemoteShell(nil) })
}
