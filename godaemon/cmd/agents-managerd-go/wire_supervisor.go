package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/personadoc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
)

type supervisorWiring struct {
	w *supwire.Wiring
}

type lazyTypingView struct{ c *core }

func (l lazyTypingView) Active(bot ports.BotID) (ports.TurnID, bool) {
	if l.c.lcSend.send == nil {
		return "", false
	}
	return l.c.lcSend.send.Typing.Active(bot)
}

func (l lazyTypingView) WhileQuiet(exclude *ports.BotID, take func() error) (bool, error) {
	if l.c.lcSend.send == nil {
		return true, take()
	}
	return l.c.lcSend.send.Typing.WhileQuiet(exclude, take)
}

func wireSupervisor(c *core) error {
	hooks := supervisorJudge{c}
	w, err := supwire.Build(supwire.Config{
		Sources: supwire.Sources{Store: c.store, Mode: c.rt.Mode, Clock: c.rt.Clock, Background: func() supwire.BackgroundCounts { return c.bgCounts },
			HostIDs: func() supwire.HostIdentities { return c.hosts.identities },
			Prompter: func() supwire.Prompter {
				if c.lcSend.send == nil || c.lcSend.send.Orchestrator == nil {
					return nil
				}
				return c.lcSend.send.Orchestrator
			},
			Queue: func() supwire.Queue {
				if c.lcSend.send == nil || c.lcSend.send.Queue == nil {
					return nil
				}
				return c.lcSend.send.Queue
			},
			Starter: func() supwire.Starter {
				if c.lcRun.start == nil {
					return nil
				}
				return c.lcRun.start
			},
			Stopper: func() supwire.Stopper {
				if c.lcRun.stop == nil {
					return nil
				}
				return c.lcRun.stop
			},
			QuotaStore: func() supwire.QuotaStore {
				if c.run.quotaStore == nil {
					return nil
				}
				return c.run.quotaStore
			},
			BotQuota:        c.supervisorBotQuota,
			Identities:      c.supervisorQuotaIdentities,
			Messages:        c.supervisorMessages,
			Processes:       c.supervisorProcesses,
			Judge:           hooks.provide,
			Login:           c.supervisorLoginProbe,
			RecordModel:     c.recordSupervisorModel,
			ApplyLive:       c.applySupervisorLive,
			BotConnected:    c.hosts.sessions.BotConnected,
			HostConnected:   hostwire.EventSessions{Sessions: c.hosts.sessions}.HostConnected,
			DaemonConnected: func() bool { return c.rt.DaemonConnection != nil && c.rt.DaemonConnection.DaemonConnected() },
			ReleaseTriage: func() (config.ReleaseTriageCfg, error) {
				cfg, err := c.hosts.cfg.Get()
				return cfg.ReleaseTriage, err
			},
			DeployBehind: func(ctx context.Context) (ports.DeployBehindInfo, error) {
				if c.deploy.now == nil {
					return ports.DeployBehindInfo{}, fmt.Errorf("%w: deploy service", supwire.ErrUnwired)
				}
				return c.deploy.now.DeployBehind(ctx)
			},
			DeployUserEscalated: func(approvalID string) bool {
				return c.deploy.now != nil && c.deploy.wait != nil && c.deploy.userEscalated(approvalID)
			},
			DeployUserInterruptCall: func(approvalID string) bool {
				return c.deploy.now != nil && c.deploy.wait != nil && c.deploy.userInterruptCall(approvalID)
			},
			ActiveVoiceCall: func() (string, bool) {
				return c.calls.ActiveCall()
			},
			PhoneInUse:               c.phone.Blocks,
			Typing:                   lazyTypingView{c},
			ReleaseTriageHealthProbe: c.triageHealthProbe,
			DueActionsSnapshot:       c.dueActionsSnapshot,
			QuotaSnapshot:            c.supervisorQuotaSnapshot,
		},
		Hosts:  c.hostLinks,
		Guards: c.guardPending,
		GuardReported: func(host string) bool {
			return c.hosts.guards != nil && c.hosts.guards.Reported(host)
		},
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
		DataDir:         c.dataRoot(),
		PersonaDoc:      personadoc.Patrol(),
		EmbeddedCLI:     herdrshim.AgmShim(),
		Setup:           supervisorSetup(c),
		Supervisor:      c.supervisorControllerConfig,
		Thresholds:      c.supervisorThresholds,
		ResponderNotify: c.responderNotifyConfig,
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
