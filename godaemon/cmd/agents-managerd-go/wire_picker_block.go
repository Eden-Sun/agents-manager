package main

import (
	"context"
	"errors"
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
	c.loops = append(c.loops, loop{name: "picker-safety-stop", restartable: true, run: func(ctx context.Context) {
		rx := c.turns.Subscribe()
		defer rx.Close()
		for {
			event, err := rx.Recv(ctx)
			var lagged *eventbus.LaggedError
			switch {
			case errors.As(err, &lagged):
				continue
			case err != nil:
				return
			case event.Status == "failed" || event.Status == "completed" || event.Status == "completed_fallback":
				deps.NoteTurn(ctx, string(event.TurnID))
			}
		}
	}})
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
