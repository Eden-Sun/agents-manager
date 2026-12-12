package hostshell

import (
	"context"
	"slices"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HostClients interface {
	ClientFor(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error)
	SessionForHost(ctx context.Context, host string) string
}

type HostHomes interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type HostAccess struct {
	Clients HostClients
	Homes   HostHomes
}

var _ Hosts = HostAccess{}

func (h HostAccess) ClientFor(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error) {
	return h.Clients.ClientFor(ctx, host)
}

func (h HostAccess) SessionForHost(ctx context.Context, host string) (ports.SessionID, bool) {
	session := h.Clients.SessionForHost(ctx, host)
	return session, session != ""
}

func (h HostAccess) Home(ctx context.Context, host string) (string, error) {
	fence, err := h.Homes.CurrentFence(ctx, host)
	if err != nil {
		return "", up(err)
	}
	if fence == nil {
		return "", notFound("host")
	}
	home, err := h.Homes.Home(ctx, *fence)
	if err != nil {
		return "", up(err)
	}
	return home, nil
}

type DraftClearer interface {
	ClearShellDraft(ctx context.Context, host, paneID string)
}

type Effects struct {
	Drafts DraftClearer

	login atomic.Pointer[func(host, paneID string)]
	wake  atomic.Pointer[func(host, paneID string)]
}

var _ SideEffects = (*Effects)(nil)

func (e *Effects) BindLogin(forget func(host, paneID string)) { e.login.Store(&forget) }

func (e *Effects) BindStream(wake func(host, paneID string)) { e.wake.Store(&wake) }

func (e *Effects) ClearShellDraft(ctx context.Context, host, paneID string) {
	e.Drafts.ClearShellDraft(ctx, host, paneID)
}

func (e *Effects) ForgetLogin(host, paneID string) {
	if f := e.login.Load(); f != nil {
		(*f)(host, paneID)
	}
}

func (e *Effects) WakeStream(host, paneID string) {
	if f := e.wake.Load(); f != nil {
		(*f)(host, paneID)
	}
}

func (s *Service) OwnPanes(host string, add func(workspaceID, paneID string)) {
	for _, sh := range s.forHost(host) {
		add(sh.WorkspaceID, sh.PaneID)
	}
}

func (s *Service) ForgetHost(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shells = slices.DeleteFunc(s.shells, func(sh Shell) bool { return sh.Host == host })
}
