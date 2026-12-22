package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo/turbostate"
)

func (c *core) configureTurbo() {
	turbostate.Configure(turbostate.Source{
		Config: func() (config.TurboCfg, error) {
			cfg, err := c.hosts.cfg.Get()
			return cfg.Turbo, err
		},
		DefaultEffort: c.turboDefaultEffort,
		Identities:    c.turboIdentities,
	})
	c.hosts.cclass.TurboSkip = c.turboSkipAccounts
	cclass.Configure(*c.hosts.cclass)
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

func (c *core) turboIdentities(ctx context.Context, host string) ([]quota.IdentityCfg, error) {
	if c.lcRun.launcher == nil {
		return nil, errors.New("the identity sources are not wired")
	}
	list, err := c.lcRun.launcher.Identities(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]quota.IdentityCfg, len(list))
	for i, id := range list {
		out[i] = quota.IdentityCfg{Name: id.Name, Kind: id.Kind, Env: id.Env}
	}
	return out, nil
}

func (c *core) turboSkipAccounts(ctx context.Context, names []string) []string {
	hosts := []string{quota.LocalHost}
	if err := c.store.Read(func(q db.CoreConn) error {
		projects, err := db.LiveProjects(ctx, q)
		for _, p := range projects {
			if !slices.Contains(hosts, p.Host) {
				hosts = append(hosts, p.Host)
			}
		}
		return err
	}); err != nil {
		slog.Warn("turbo: cannot list the hosts; skip_identities kept as written", "error", err)
		return names
	}
	var known [][]quota.IdentityCfg
	for _, host := range hosts {
		identities, err := c.turboIdentities(ctx, host)
		if err != nil {
			slog.Debug("turbo: identities unreadable; this host is left out of the skip_identities check", "host", host, "error", err)
			continue
		}
		known = append(known, identities)
	}
	return turbo.SkipAccounts(names, known...)
}
