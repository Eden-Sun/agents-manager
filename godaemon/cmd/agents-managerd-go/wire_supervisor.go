package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
)

type supervisorWiring struct {
	w        *supwire.Wiring
	settings *supervisorSettings
}

func wireSupervisor(c *core) error {
	settings := &supervisorSettings{dataDir: c.rt.RuntimeMeta.DataDir(), last: config.DefaultSupervisorCfg()}
	w, err := supwire.Build(supwire.Config{
		Sources:     supwire.Sources{Store: c.store, Mode: c.rt.Mode, Clock: c.rt.Clock},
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
		EmbeddedCLI: herdrshim.AgmShim(),
		Supervisor:  func() controller.Config { return supervisorControllerCfg(settings.get()) },
		Thresholds:  func() health.Thresholds { return supervisorThresholds(settings.get()) },
	})
	if err != nil {
		return err
	}
	c.sup = supervisorWiring{w: w, settings: settings}
	w.AssignPorts(&c.rt)
	for _, l := range w.Loops() {
		c.loops = append(c.loops, loop{name: l.Name, restartable: l.Restartable, run: l.Run})
	}
	for _, s := range w.Recover() {
		c.recover = append(c.recover, step{order: s.Order, name: s.Name, run: s.Run})
	}
	supapi.Configure(w.APIRuntime())
	c.onShutdown = append(c.onShutdown, supapi.Reset)
	return nil
}

type supervisorSettings struct {
	dataDir string
	mu      sync.Mutex
	last    config.SupervisorCfg
	failing string
}

func (s *supervisorSettings) get() config.SupervisorCfg {
	cfg, err := config.Load(s.dataDir)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if err.Error() != s.failing {
			s.failing = err.Error()
			slog.Warn("supervisor settings kept the last readable [supervisor]", "error", err)
		}
		return s.last
	}
	s.failing = ""
	s.last = cfg.Supervisor
	return s.last
}

func supervisorControllerCfg(s config.SupervisorCfg) controller.Config {
	return controller.Config{
		NotifyIntervalSecs:      s.NotifyIntervalSecs,
		NotifyAckDeadlineSecs:   s.NotifyAckDeadlineSecs,
		NotifyMaxAttempts:       s.NotifyMaxAttempts,
		AssignmentQueueWaitSecs: s.AssignmentQueueWaitSecs,
	}
}

func supervisorThresholds(s config.SupervisorCfg) health.Thresholds {
	return health.NewThresholds(int64(s.HostDisconnectedSecs), int64(s.BotStoppedSecs), int64(s.AssignmentStalledSecs), s.NotifyMaxAttempts, supwire.ApprovalStalledAfterSecs)
}
