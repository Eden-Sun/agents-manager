package loginassist

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HostFences interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type HostSessions interface {
	SessionForHost(ctx context.Context, host string) string
}

type HostAccess struct {
	Fences   HostFences
	Sessions HostSessions
}

var _ Hosts = HostAccess{}

func (h HostAccess) Fence(ctx context.Context, host string) (ports.HostFence, ports.SessionID, bool) {
	fence, err := h.Fences.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return ports.HostFence{}, "", false
	}
	return *fence, h.Sessions.SessionForHost(ctx, host), true
}
