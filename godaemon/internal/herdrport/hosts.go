package herdrport

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HostSessions interface {
	SessionForHost(ctx context.Context, host string) string
	SessionConnected(ctx context.Context, host, session string) bool
}

type Fences interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type Hosts struct {
	Fences   Fences
	Sessions HostSessions
	Routes   Routes
}

func (h *Hosts) SessionForHost(ctx context.Context, host string) string {
	return h.Sessions.SessionForHost(ctx, host)
}

func (h *Hosts) ClientFor(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error) {
	if _, ok := h.Routes.HostClient(host); !ok {
		return ports.HostFence{}, "", &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	}
	session := h.Sessions.SessionForHost(ctx, host)
	if session == "" {
		return ports.HostFence{}, "", upstreamf("host `%s` has no Herdr session configured", host)
	}
	if !h.Sessions.SessionConnected(ctx, host, session) {
		return ports.HostFence{}, "", upstreamf("host `%s` is not connected", host)
	}
	if c, ok := h.Routes.SessionClient(host, session); !ok || c == nil {
		return ports.HostFence{}, "", upstreamf("Herdr session `%s` for host `%s` is not configured", session, host)
	}
	fence, err := h.Fences.CurrentFence(ctx, host)
	if err != nil {
		return ports.HostFence{}, "", &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
	}
	if fence == nil {
		return ports.HostFence{}, "", upstreamf("host `%s` is not connected", host)
	}
	return *fence, session, nil
}

func upstreamf(format string, args ...any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf(format, args...)}
}
