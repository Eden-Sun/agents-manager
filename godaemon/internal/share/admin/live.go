package admin

import (
	"context"
	"errors"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type HostFences interface {
	Authority
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type HostLinks interface {
	Connected(host string) bool
	RemotePath(host string) string
}

type Conns struct {
	Auth     HostFences
	IO       Transport
	Links    HostLinks
	Instance func() (string, bool)
	Missing  func() string
}

func (c Conns) RemoteWired() error {
	if c.Auth == nil || c.IO == nil || c.Links == nil || c.Instance == nil {
		return fmt.Errorf("%w: share host connection", ErrNotWired)
	}
	if c.Missing != nil {
		if what := c.Missing(); what != "" {
			return fmt.Errorf("%w: %s", ErrNotWired, what)
		}
	}
	return nil
}

type connInfo struct {
	links    HostLinks
	instance func() (string, bool)
}

func (i connInfo) Connected(host string) bool    { return i.links != nil && i.links.Connected(host) }
func (i connInfo) RemotePath(host string) string { return i.links.RemotePath(host) }
func (i connInfo) Instance() (string, bool) {
	if i.instance == nil {
		return "", false
	}
	return i.instance()
}

func (c Conns) Info() ConnInfo { return connInfo{links: c.Links, instance: c.Instance} }

func (c Conns) HostConn(ctx context.Context, host string) (*FencedConn, bool) {
	if c.Auth == nil || c.IO == nil || c.Links == nil || host == hosts.LocalHost {
		return nil, false
	}
	fence, err := c.Auth.Fence(ctx, ports.HostID(host))
	if err != nil || fence == nil {
		return nil, false
	}
	return &FencedConn{Fence: *fence, Auth: c.Auth, IO: c.IO, Info: c.Info()}, true
}

type LiveSiteEnv struct {
	Store   Store
	Conns   Conns
	DataDir string
}

func (e LiveSiteEnv) ShareSiteRow(ctx context.Context, botID string, includeDeleted bool) (*SiteRow, error) {
	return e.Store.ShareSiteRow(ctx, botID, includeDeleted)
}

func (e LiveSiteEnv) HostConn(ctx context.Context, host string) (*FencedConn, bool) {
	return e.Conns.HostConn(ctx, host)
}

func (e LiveSiteEnv) RemoteWired() error { return e.Conns.RemoteWired() }

func (e LiveSiteEnv) LocalOutbox(botID string) (string, bool) {
	return outbox.DirFor(e.DataDir, botID)
}

func (e LiveSiteEnv) Instance() (string, bool) { return e.Conns.Info().Instance() }

type IdentityLookup interface {
	LocalIdentityEnv(name string) (map[string]string, bool)
}

type LiveIdentities struct{ Lookup IdentityLookup }

func (l LiveIdentities) LocalIdentityEnv(_ context.Context, identity string) map[string]string {
	if l.Lookup != nil {
		if env, ok := l.Lookup.LocalIdentityEnv(identity); ok && env != nil {
			return env
		}
	}
	return nil
}

type ModelLister interface {
	List(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error)
}

type LiveModels struct{ Lister ModelLister }

func (m LiveModels) ClaudeModels(ctx context.Context, identity *string) (any, error) {
	if m.Lister == nil {
		return nil, errors.New("model list not wired")
	}
	v, err := m.Lister.List(ctx, hosts.LocalHost, "claude", identity, false)
	if err != nil {
		return nil, err
	}
	return v, nil
}
