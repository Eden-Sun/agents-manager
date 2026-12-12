package mgr

import (
	"context"
	"log/slog"
	"reflect"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ctxcut"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ToolCache interface {
	HerdrCLI(host string) *string
	SetHerdrCLI(host string, cli *string, current func() bool) bool
}

func (m *Manager) VersionSummary(name string, connected bool, cli *string) herdr.VersionSummary {
	var server *herdr.Pong
	if connected {
		if c := m.Client(name); c != nil {
			if p, ok := c.LastPong(); ok {
				server = &p
			}
		}
	}
	return herdr.Summary(server, cli)
}

func (m *Manager) RefreshVersion(ctx context.Context, name string, fence ports.HostFence, cli *string, tools ToolCache) bool {
	st, _ := m.StatusOf(name)
	connected := st.Connected
	before := m.VersionSummary(name, connected, tools.HerdrCLI(name))
	if c := m.Client(name); c != nil {
		_, _ = c.PingContext(ctx)
	}
	if ctxcut.Err(ctx) != nil {
		return false
	}
	current := func() bool {
		ok, err := m.auth.IsCurrent(ctx, fence)
		return err == nil && ok
	}
	if !tools.SetHerdrCLI(name, cli, current) {
		slog.Info("herdr version probe superseded by a reconnect/reconfigure; discarded", "host", name)
		return false
	}
	after := m.VersionSummary(name, connected, tools.HerdrCLI(name))
	if reflect.DeepEqual(before, after) {
		return false
	}
	slog.Info("herdr version changed", "host", name)
	m.cfg.Hooks.HostChanged(ctx, fence)
	return true
}
