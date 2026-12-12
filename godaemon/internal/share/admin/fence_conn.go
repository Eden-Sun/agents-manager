package admin

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func (c Conns) ForFence(fence ports.HostFence) *FencedConn {
	return &FencedConn{Fence: fence, Auth: c.Auth, IO: c.IO, Info: c.Info()}
}
