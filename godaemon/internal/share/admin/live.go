package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ExecPort interface {
	Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error)
}

type StreamPort interface {
	ExecStream(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (io.ReadCloser, error)
}

var ErrStreamUnsupported = errors.New("remote streaming is not supported by this host exec port")

type HostTransport struct {
	Port    ExecPort
	Streams StreamPort
}

func (t HostTransport) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte, timeout time.Duration) ([]byte, error) {
	if t.Port == nil {
		return nil, errConnNotWired
	}
	if fence.HostID == hosts.LocalHost {
		return nil, errors.New("share transport called on the local host")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := t.Port.Exec(ctx, fence, script, stdin)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("ssh to %s timed out", fence.HostID)
		}
		return nil, err
	}
	if res.ExitCode != 0 {
		stderr := strings.TrimSpace(res.Stderr)
		if stderr == "" {
			stderr = "no stderr"
		}
		return nil, fmt.Errorf("ssh %s failed (exit %d): %s", fence.HostID, res.ExitCode, stderr)
	}
	if res.StdoutTruncated {
		return nil, fmt.Errorf("ssh %s output was truncated", fence.HostID)
	}
	return []byte(res.Stdout), nil
}

func (t HostTransport) Stream(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (io.ReadCloser, error) {
	if fence.HostID == hosts.LocalHost {
		return nil, errors.New("share stream called on the local host")
	}
	if t.Streams == nil {
		return nil, ErrStreamUnsupported
	}
	return t.Streams.ExecStream(ctx, fence, script, stdin)
}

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
	return map[string]string{}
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
