package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/panes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

type panesWiring struct {
	svc *reconcile.Panes
}

var _ hostshell.TrackedPanes = (*reconcile.Panes)(nil)

type sealedPaneHerdr struct {
	ports.HerdrPort
	refuse func(string) error
}

func (h sealedPaneHerdr) PaneFocus(context.Context, ports.HostFence, ports.SessionID, string) error {
	return h.refuse("pane.focus")
}

func (h sealedPaneHerdr) PaneClose(context.Context, ports.HostFence, ports.SessionID, string) error {
	return h.refuse("pane.close")
}

func (h sealedPaneHerdr) TabClose(context.Context, ports.HostFence, ports.SessionID, string) (bool, error) {
	return false, h.refuse("tab.close")
}

func (c *core) paneHerdr() reconcile.PaneHerdr {
	if c.rt.Mode == ports.ModeLive {
		return c.rt.HerdrPort
	}
	return sealedPaneHerdr{HerdrPort: c.rt.HerdrPort, refuse: c.outbound.guard}
}

func wireAPIPanes(c *core) error {
	svc := c.run.reconcile.panes
	authority, err := panes.NewAuthority(panes.AuthorityDeps{Store: c.store, Hosts: c.hosts.auth, Sessions: c.hosts.sessions, Herdr: c.rt.HerdrPort, OnPhone: c.holds.OnPhone})
	if err != nil {
		return err
	}
	if err := panes.Configure(panes.Runtime{Panes: svc, Authority: authority}); err != nil {
		return err
	}
	c.panes = panesWiring{svc: svc}
	c.onShutdown = append(c.onShutdown, panes.Reset)
	return nil
}
