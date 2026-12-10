package admin

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Authority interface {
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Transport interface {
	Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte, timeout time.Duration) ([]byte, error)
	Stream(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (io.ReadCloser, error)
}

type ConnInfo interface {
	Connected(host string) bool
	RemotePath(host string) string
	Instance() (string, bool)
}

type FencedConn struct {
	Fence ports.HostFence
	Auth  Authority
	IO    Transport
	Info  ConnInfo
}

var errConnNotWired = errors.New("share host connection is not wired")

func (c *FencedConn) Name() string { return c.Fence.HostID }

func (c *FencedConn) Instance() (string, bool) {
	if c == nil || c.Info == nil {
		return "", false
	}
	return c.Info.Instance()
}

func (c *FencedConn) RemotePath() string {
	if c == nil || c.Info == nil {
		return ""
	}
	return c.Info.RemotePath(c.Fence.HostID)
}

func (c *FencedConn) IsConnected() bool {
	if c == nil || c.Info == nil || c.Auth == nil || c.IO == nil {
		return false
	}
	return c.Info.Connected(c.Fence.HostID)
}

func (c *FencedConn) IsCurrentNow() bool {
	if c == nil || c.Auth == nil {
		return false
	}
	ok, err := c.Auth.IsCurrent(context.Background(), c.Fence)
	return err == nil && ok
}

func (c *FencedConn) fenced(ctx context.Context, op func(context.Context) error) error {
	if c == nil || c.Auth == nil || c.IO == nil {
		return errConnNotWired
	}
	ran, err := c.Auth.RunIfCurrent(ctx, c.Fence, op)
	if err != nil {
		return err
	}
	if !ran {
		return errors.New("host `" + c.Fence.HostID + "` authority superseded; the share site must be re-resolved")
	}
	return nil
}

func (c *FencedConn) Home(ctx context.Context) (string, error) {
	var home string
	err := c.fenced(ctx, func(ctx context.Context) error {
		h, err := c.Auth.Home(ctx, c.Fence)
		home = h
		return err
	})
	return home, err
}

func (c *FencedConn) ExecTimeout(ctx context.Context, script string, timeout time.Duration) ([]byte, error) {
	var out []byte
	err := c.fenced(ctx, func(ctx context.Context) error {
		o, err := c.IO.Exec(ctx, c.Fence, script, nil, timeout)
		out = o
		return err
	})
	return out, err
}

func (c *FencedConn) ExecPathTimeout(ctx context.Context, script string, timeout time.Duration) ([]byte, error) {
	return c.ExecTimeout(ctx, hosts.RemotePathPrefix(c.RemotePath())+script, timeout)
}

func (c *FencedConn) ExecStdin(ctx context.Context, script string, data []byte, timeout time.Duration) ([]byte, error) {
	if data == nil {
		data = []byte{}
	}
	var out []byte
	err := c.fenced(ctx, func(ctx context.Context) error {
		o, err := c.IO.Exec(ctx, c.Fence, script, data, timeout)
		out = o
		return err
	})
	return out, err
}

func (c *FencedConn) Stream(ctx context.Context, script string, stdin []byte) (io.ReadCloser, error) {
	var rc io.ReadCloser
	err := c.fenced(ctx, func(ctx context.Context) error {
		r, err := c.IO.Stream(ctx, c.Fence, script, stdin)
		rc = r
		return err
	})
	return rc, err
}
