package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

func (c *core) writeRemotePrivateFile(ctx context.Context, fence ports.HostFence, dir, name string, data []byte) error {
	if c.rt.Mode != ports.ModeLive {
		return ports.NewPortError(ports.PortUnavailable, "remote private file write is live-only")
	}
	return admin.WritePrivateFiles(ctx, c.share.conns.ForFence(fence), dir, []admin.PrivateFile{{Name: name, Data: data}})
}
