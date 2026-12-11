package probews

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type SocketOf func(ctx context.Context, host ports.HostID, session ports.SessionID) (string, bool)

type Sessions struct {
	Registry *Registry
	SocketOf SocketOf
}

func (s Sessions) IsProbeWorkspace(ctx context.Context, host ports.HostID, session ports.SessionID, workspaceID string) bool {
	socket, ok := s.SocketOf(ctx, host, session)
	return ok && s.Registry.IsProbe(socket, workspaceID)
}

func (s Sessions) IsOursWorkspace(ctx context.Context, host ports.HostID, session ports.SessionID, workspaceID string) bool {
	socket, ok := s.SocketOf(ctx, host, session)
	return ok && s.Registry.IsOurs(socket, workspaceID)
}
