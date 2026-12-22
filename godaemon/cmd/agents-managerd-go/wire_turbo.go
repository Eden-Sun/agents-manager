package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo/turbostate"
)

func (c *core) configureTurbo() {
	turbostate.Configure(turbostate.Source{
		Config: func() (config.TurboCfg, error) {
			cfg, err := c.hosts.cfg.Get()
			return cfg.Turbo, err
		},
		DefaultEffort: c.turboDefaultEffort,
	})
	c.onShutdown = append(c.onShutdown, turbostate.Reset)
}

func (c *core) turboDefaultEffort(ctx context.Context, bot db.Bot) (string, error) {
	model := ""
	if bot.Model != nil {
		model = *bot.Model
	}
	if c.run.models == nil {
		return runaux.ClaudeBuiltinDefaultEffort(model), nil
	}
	var host string
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return "", err
	}
	return c.run.models.ClaudeDefaultEffort(ctx, host, bot.Identity, model)
}
