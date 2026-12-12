package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/idlesleep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
)

const (
	orderRetireSleepMarkers = 1
	orderResponderMerge     = supwire.OrderSupervisor - 1

	stepRetireSleepMarkers = "retire legacy sleep markers"
	stepResponderMerge     = "supervisor responder merge into manager project"
)

type supervisorBootWiring struct {
	retireSleepMarkers func(context.Context) error
	mergeResponder     func(context.Context) error
}

func wireSupervisorBoot(c *core) error {
	c.supBoot = supervisorBootWiring{
		retireSleepMarkers: func(ctx context.Context) error { return idlesleep.RetireLegacySleepMarkers(ctx, c.store) },
		mergeResponder: func(ctx context.Context) error {
			if _, err := responder.MergeIntoManagerProject(ctx, responderEnvDeps(c)); err != nil {
				slog.Warn("AGM 協調者併回巡檢的專案失敗，這一輪維持原樣", "error", err)
			}
			return nil
		},
	}
	c.recover = append(c.recover,
		step{order: orderRetireSleepMarkers, name: stepRetireSleepMarkers, run: c.supBoot.retireSleepMarkers},
		step{order: orderResponderMerge, name: stepResponderMerge, run: c.supBoot.mergeResponder},
	)
	return nil
}

func responderEnvDeps(c *core) responder.EnvDeps {
	s := supervisorSetup(c)
	return responder.EnvDeps{
		Store:     c.store,
		FS:        c.rt.LocalFS,
		Projector: responder.ConfigEnv{Config: s.Config, Read: s.Read, Shell: s.Shell},
		Emit: func(kind string, payload map[string]any) {
			if err := c.bus.Emit(context.Background(), kind, payload); err != nil {
				slog.Warn("supervisor event was not published", "kind", kind, "error", err)
			}
		},
		DataDir:    c.dataRoot(),
		Port:       s.Port,
		PersonaDoc: s.ResponderDoc,
		CLI:        []byte(herdrshim.AgmShim()),
	}
}
