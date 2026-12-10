package mgr

import (
	"context"
	"fmt"
	"log/slog"
	"net"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func (m *Manager) ForwardLoopback(ctx context.Context, name string, local, remote uint16) error {
	return m.ControlForward(ctx, name, "forward", local, remote)
}

func (m *Manager) CancelLoopbackForward(ctx context.Context, name string, local, remote uint16) error {
	return m.ControlForward(ctx, name, "cancel", local, remote)
}

func (m *Manager) CurrentGeneration(name string) (gen uint64, connected bool, known bool) {
	if name == hosts.LocalHost {
		m.local.mu.Lock()
		connected = m.local.connected
		m.local.mu.Unlock()
		return m.auth.LocalGeneration(), connected, true
	}
	m.mu.Lock()
	r := m.runs[name]
	m.mu.Unlock()
	if r == nil {
		return 0, false, false
	}
	return r.gen, r.isConnected(), true
}

type Tunnel struct {
	M *Manager
}

func (t Tunnel) Open(ctx context.Context, host string, remote uint16) (uint16, uint64, error) {
	if t.M == nil {
		return 0, 0, fmt.Errorf("unknown host `%s`", host)
	}
	gen, connected, known := t.M.CurrentGeneration(host)
	if !known {
		return 0, 0, fmt.Errorf("unknown host `%s`", host)
	}
	if !connected {
		return 0, 0, fmt.Errorf("host `%s` is not connected", host)
	}
	local, err := freeLoopbackPort()
	if err != nil {
		return 0, 0, err
	}
	if err := t.M.ForwardLoopback(ctx, host, local, remote); err != nil {
		return 0, 0, err
	}
	return local, gen, nil
}

func (t Tunnel) Close(ctx context.Context, host string, local, remote uint16) {
	if t.M == nil {
		return
	}
	if _, _, known := t.M.CurrentGeneration(host); !known {
		return
	}
	if err := t.M.CancelLoopbackForward(ctx, host, local, remote); err != nil {
		slog.Warn("preview proxy: cannot cancel the SSH forward", "host", host, "local", local, "remote", remote, "error", err)
	}
}

func (t Tunnel) Generation(_ context.Context, host string) (uint64, bool) {
	if t.M == nil {
		return 0, false
	}
	gen, connected, known := t.M.CurrentGeneration(host)
	if !known || !connected {
		return 0, false
	}
	return gen, true
}

func freeLoopbackPort() (uint16, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port), nil
}
