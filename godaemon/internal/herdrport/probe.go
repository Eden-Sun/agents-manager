package herdrport

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	probeSessionPolls = 30
	probeSessionPoll  = 500 * time.Millisecond
)

type ProbeServer struct {
	Start func() error
	Sleep func(ctx context.Context, d time.Duration) error
}

func probeServerCommand() *exec.Cmd {
	return exec.Command("/bin/sh", "-lc", fmt.Sprintf("exec herdr --session %s server", ports.ProbeSession))
}

func StartProbeServer() error {
	cmd := probeServerCommand()
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (p *Port) WorkspaceClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) error {
	return do(p, ctx, fence, session, func(c *herdr.Client) error { return c.WorkspaceClose(workspaceID) })
}

func (p *Port) ProbeSocket(ctx context.Context, fence ports.HostFence, session ports.SessionID) (string, error) {
	c, err := p.client(ctx, fence, session)
	if err != nil {
		return "", err
	}
	return c.Socket(), nil
}

func (p *Port) EnsureProbeSession(ctx context.Context, fence ports.HostFence) (ports.SessionID, error) {
	if fence.HostID != ports.ProbeSessionHost {
		return "", ports.NewPortError(ports.PortInvalidInput, "the probe session only exists on the local host")
	}
	c, err := p.client(ctx, fence, ports.ProbeSession)
	if err != nil {
		return "", err
	}
	up := func() (bool, error) {
		return inFence(p, ctx, fence, func() (bool, error) {
			_, err := c.Ping()
			return err == nil, nil
		})
	}
	if ok, err := up(); err != nil || ok {
		return sessionIf(ok), err
	}
	if p.Probe.Start == nil {
		return "", ports.NewPortError(ports.PortUnavailable, fmt.Sprintf("the `%s` herdr session is down and no starter is wired", ports.ProbeSession))
	}
	if _, err := inFence(p, ctx, fence, func() (struct{}, error) {
		if err := p.Probe.Start(); err != nil {
			return struct{}{}, fmt.Errorf("could not start the `%s` herdr session: %w", ports.ProbeSession, err)
		}
		return struct{}{}, nil
	}); err != nil {
		return "", err
	}
	sleep := p.Probe.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	for range probeSessionPolls {
		if err := sleep(ctx, probeSessionPoll); err != nil {
			return "", err
		}
		if ok, err := up(); err != nil || ok {
			return sessionIf(ok), err
		}
	}
	return "", ports.NewPortError(ports.PortUnavailable, fmt.Sprintf("the `%s` herdr session did not come up", ports.ProbeSession))
}

func sessionIf(up bool) ports.SessionID {
	if up {
		return ports.ProbeSession
	}
	return ""
}
