package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

func (c *core) wirePickerBlock(deps *expertcluster.Deps) {
	deps.Hold = func() (rq.HoldDeps, error) { return turnErrHits{c: c, owed: c.lcErr.marks}.deps() }
	deps.Rules = c.executorRules
	deps.Safety = expertcluster.NewSafetyStore(c.dataRoot())
	c.turns.Observe(func(event eventbus.TurnEvent) {
		if event.IsDone() {
			deps.NoteTurn(context.Background(), string(event.TurnID))
		}
	})
	c.lcSend.send.Guards.SetLoginRefused(deps.NoteLoginScreen)
	c.lcRun.start.SetLoginRefused(deps.NoteRefusedStart)
}

func (c *core) executorRules(ctx context.Context) []config.ExecutorRuleCfg {
	if c.hosts.cfg == nil {
		return nil
	}
	cfg, err := c.hosts.cfg.Fresh(ctx)
	if err != nil {
		slog.Warn("executor rules are unreadable; no pool is treated as first", "error", err)
		return nil
	}
	return cfg.ExecutorRules
}
