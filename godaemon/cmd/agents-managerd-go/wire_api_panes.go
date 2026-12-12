package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/panes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/panelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
)

type panesWiring struct {
	svc  *reconcile.Panes
	side *reconcile.Side
	live *panelive.Cache
}

var _ hostshell.TrackedPanes = (*reconcile.Panes)(nil)

type paneHostSessions struct{ pendingSessions }

var _ runwire.HostSessions = paneHostSessions{}

func (s paneHostSessions) IsConnected(ctx context.Context, fence ports.HostFence, session ports.SessionID) (bool, error) {
	return s.c.rt.HostRuntime.IsConnected(ctx, fence, session)
}

type sealedPaneHerdr struct {
	ports.HerdrPort
	deny *denyPort
}

func (h sealedPaneHerdr) PaneFocus(context.Context, ports.HostFence, ports.SessionID, string) error {
	return h.deny.refuse("pane.focus")
}

func (h sealedPaneHerdr) PaneClose(context.Context, ports.HostFence, ports.SessionID, string) error {
	return h.deny.refuse("pane.close")
}

func (h sealedPaneHerdr) TabClose(context.Context, ports.HostFence, ports.SessionID, string) (bool, error) {
	return false, h.deny.refuse("tab.close")
}

func (c *core) paneHerdr() reconcile.PaneHerdr {
	if c.rt.Mode == ports.ModeLive {
		return c.rt.HerdrPort
	}
	return sealedPaneHerdr{HerdrPort: c.rt.HerdrPort, deny: c.deny}
}

func wireAPIPanes(c *core) error {
	live := panelive.New(c.rt.Clock.Now)
	side := &reconcile.Side{Store: c.store, Events: c.bus, Live: live}
	svc, err := reconcile.NewPanes(reconcile.PaneDeps{
		Store:  c.store,
		Hosts:  runwire.PaneHosts{Hosts: runwire.Hosts{Auth: c.hosts.auth, Sessions: paneHostSessions{pendingSessions{c}}}},
		Herdr:  c.paneHerdr(),
		Probe:  c.rt.PaneProbe,
		Side:   side,
		Events: c.bus,
	})
	if err != nil {
		return err
	}
	authority, err := panes.NewAuthority(panes.AuthorityDeps{Store: c.store, Hosts: c.hosts.auth, Sessions: c.hosts.sessions, Herdr: c.rt.HerdrPort})
	if err != nil {
		return err
	}
	if err := panes.Configure(panes.Runtime{Panes: svc, Authority: authority}); err != nil {
		return err
	}
	c.panes = panesWiring{svc: svc, side: side, live: live}
	c.onShutdown = append(c.onShutdown, panes.Reset)
	return nil
}
