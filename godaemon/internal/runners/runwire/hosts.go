package runwire

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

type Authority interface {
	Names() []string
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

type HostSessions interface {
	SessionForHost(ctx context.Context, host ports.HostID) (ports.SessionID, bool)
	IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error)
}

type Hosts struct {
	Auth     Authority
	Sessions HostSessions
	Instance func() (string, bool)
}

func (h Hosts) known(host string) bool {
	for _, name := range h.Auth.Names() {
		if name == host {
			return true
		}
	}
	return false
}

func (h Hosts) fence(ctx context.Context, host string) (ports.HostFence, bool) {
	f, err := h.Auth.Fence(ctx, host)
	if err != nil || f == nil {
		return ports.HostFence{}, false
	}
	return *f, true
}

func (h Hosts) connected(ctx context.Context, host string) bool {
	session, ok := h.Sessions.SessionForHost(ctx, host)
	if !ok {
		return false
	}
	f, ok := h.fence(ctx, host)
	if !ok {
		return false
	}
	up, err := h.Sessions.IsConnected(ctx, f, session)
	return err == nil && up
}

func (h Hosts) isCurrent(ctx context.Context, fence ports.HostFence) bool {
	ok, err := h.Auth.IsCurrent(ctx, fence)
	return err == nil && ok
}

type HostState struct{ Hosts }

var _ reconcile.HostState = HostState{}

func (h HostState) HasSession(ctx context.Context, host string) bool {
	_, ok := h.Sessions.SessionForHost(ctx, host)
	return ok
}

func (h HostState) Connected(ctx context.Context, host string) bool { return h.connected(ctx, host) }

func (h HostState) Fence(ctx context.Context, host string) (ports.HostFence, bool) {
	return h.fence(ctx, host)
}

func (h HostState) IsCurrent(ctx context.Context, fence ports.HostFence) bool {
	return h.isCurrent(ctx, fence)
}

type PassHosts struct{ Hosts }

var _ reconcile.PassHosts = PassHosts{}

func (h PassHosts) SessionForHost(ctx context.Context, host string) (string, bool) {
	return h.Sessions.SessionForHost(ctx, host)
}

func (h PassHosts) Fence(ctx context.Context, host, _ string) (ports.HostFence, bool) {
	return h.fence(ctx, host)
}

func (h PassHosts) Isolated() bool {
	_, isolated := h.Instance()
	return isolated
}

type PaneHosts struct{ Hosts }

var _ reconcile.PaneHosts = PaneHosts{}

func (h PaneHosts) ClientFor(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error) {
	if !h.known(host) {
		return ports.HostFence{}, "", &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	}
	session, ok := h.Sessions.SessionForHost(ctx, host)
	if !ok {
		return ports.HostFence{}, "", upstream(fmt.Sprintf("host `%s` has no Herdr session configured", host))
	}
	f, ok := h.fence(ctx, host)
	if !ok {
		return ports.HostFence{}, "", upstream(fmt.Sprintf("Herdr session `%s` for host `%s` is not configured", session, host))
	}
	if up, err := h.Sessions.IsConnected(ctx, f, session); err != nil || !up {
		return ports.HostFence{}, "", upstream(fmt.Sprintf("host `%s` is not connected", host))
	}
	return f, session, nil
}

func (h PaneHosts) SessionForHost(ctx context.Context, host string) string {
	session, _ := h.Sessions.SessionForHost(ctx, host)
	return session
}

func upstream(message string) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

type HostNames struct{ Auth Authority }

var _ reconcile.HostNames = HostNames{}

func (h HostNames) Names(context.Context) []string { return h.Auth.Names() }
