package tools

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type RemotePathExec struct {
	ports.HostExecPort
	Resolve func(ports.HostID) (hostexec.HostEntry, bool)
}

func (e RemotePathExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	if fence.HostID != hosts.LocalHost {
		entry, ok := e.Resolve(fence.HostID)
		if !ok || entry.Generation != fence.Generation {
			return ports.ExecResult{}, ports.NewPortError(ports.PortConflict, "stale host fence")
		}
		cmd = hosts.RemotePathPrefix(entry.Cfg.RemotePath) + cmd
	}
	return e.HostExecPort.Exec(ctx, fence, cmd, stdin)
}
