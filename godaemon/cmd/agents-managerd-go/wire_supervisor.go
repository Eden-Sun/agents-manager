package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/personadoc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
)

type supervisorWiring struct {
	w *supwire.Wiring
}

func wireSupervisor(c *core) error {
	w, err := supwire.Build(supwire.Config{
		Sources: supwire.Sources{Store: c.store, Mode: c.rt.Mode, Clock: c.rt.Clock, Background: func() supwire.BackgroundCounts { return c.bgCounts },
			HostIDs: func() supwire.HostIdentities { return c.hosts.identities },
		},
		Hosts:       c.hostLinks,
		Guards:      c.guardPending,
		Locks:       c.rt.BotLock,
		FS:          c.rt.LocalFS,
		Panes:       supwire.LazyPanes{Get: func() ports.RunPaneReader { return c.rt.RunPaneReader }, Mode: c.rt.Mode},
		Herdr:       c.rt.HerdrPort,
		HostRuntime: supwire.LazyHostRuntime{Get: func() ports.HostRuntime { return c.rt.HostRuntime }, Mode: c.rt.Mode},
		TurnBus:     c.turns,
		Spawner:     c.state.Background,
		Emit: func(kind string, payload map[string]any) {
			if err := c.bus.Emit(context.Background(), kind, payload); err != nil {
				slog.Warn("supervisor event was not published", "kind", kind, "error", err)
			}
		},
		DataDir:     c.shadowRoot,
		PersonaDoc:  personadoc.Patrol(),
		EmbeddedCLI: herdrshim.AgmShim(),
		Setup:       supervisorSetup(c),
		Supervisor:  supwire.DefaultSupervisorConfig,
		Thresholds:  supwire.DefaultThresholds,
	})
	if err != nil {
		return err
	}
	c.sup = supervisorWiring{w: w}
	w.AssignPorts(&c.rt)
	for _, l := range w.Loops() {
		c.loops = append(c.loops, loop{name: l.Name, restartable: l.Restartable, run: l.Run})
	}
	for _, s := range append(w.SetupRecover(), w.Recover()...) {
		c.recover = append(c.recover, step{order: s.Order, name: s.Name, run: s.Run})
	}
	supapi.Configure(w.APIRuntime())
	c.onShutdown = append(c.onShutdown, supapi.Reset)
	return nil
}
