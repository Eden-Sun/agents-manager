package turbostate

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

const (
	sqlSupervisor = "SELECT 1 FROM supervisors WHERE bot_id = ? UNION ALL SELECT 1 FROM supervisor_roles WHERE bot_id = ? LIMIT 1"
	sqlLastEffort = "SELECT runtime_effort FROM runs WHERE bot_id = ? AND runtime_effort IS NOT NULL AND runtime_effort <> '' ORDER BY rowid DESC LIMIT 1"
	cliDefault    = "default"
)

type Source struct {
	Config        func() (config.TurboCfg, error)
	DefaultEffort func(ctx context.Context, bot db.Bot) (string, error)
	Identities    func(ctx context.Context, host string) ([]quota.IdentityCfg, error)
}

var current atomic.Pointer[Source]

func Configure(s Source) { current.Store(&s) }

func Reset() { current.Store(nil) }

func Resolve(ctx context.Context, q db.CoreConn, bot db.Bot) (turbo.Decision, error) {
	cfg, in, err := input(ctx, q, bot)
	if err != nil {
		return turbo.Decision{}, err
	}
	return turbo.Decide(cfg, in), nil
}

func ResolveLaunch(ctx context.Context, q db.CoreConn, bot db.Bot) (turbo.Decision, error) {
	cfg, in, err := input(ctx, q, bot)
	if err != nil {
		return turbo.Decision{}, err
	}
	d := turbo.Decide(cfg, in)
	src := current.Load()
	if !d.Applies || d.Effort != nil || src.DefaultEffort == nil {
		return d, nil
	}
	if in.DefaultEffort, err = src.DefaultEffort(ctx, bot); err != nil {
		slog.Warn("turbo: no default effort; starting on the configured model for this run", "bot", bot.ID, "error", err)
		return turbo.Decision{Reason: turbo.ReasonEffort}, nil
	}
	return turbo.Decide(cfg, in), nil
}

func Apply(bot db.Bot, d turbo.Decision) db.Bot {
	if !d.Applies {
		return bot
	}
	model := d.Model
	bot.Model = &model
	if d.Effort != nil {
		bot.Effort = d.Effort
	}
	return bot
}

func input(ctx context.Context, q db.CoreConn, bot db.Bot) (config.TurboCfg, turbo.Input, error) {
	in := turbo.Input{
		Kind:     bot.Kind,
		Model:    bot.Model,
		Child:    bot.ParentBotID != nil || bot.ManagedBy == "child",
		Identity: bot.Identity,
		Effort:   bot.Effort,
	}
	src := current.Load()
	if src == nil {
		return config.TurboCfg{}, in, nil
	}
	cfg, err := src.Config()
	if err != nil || !cfg.Enabled || bot.Kind != turbo.Kind {
		return cfg, in, err
	}
	if len(cfg.SkipIdentities) > 0 && src.Identities != nil {
		host, err := db.BotHost(ctx, q, bot.ID)
		if err != nil {
			return cfg, in, err
		}
		if identities, err := src.Identities(ctx, host); err != nil {
			slog.Debug("turbo: identities unreadable; matching skip_identities by name", "bot", bot.ID, "host", host, "error", err)
		} else {
			account := turbo.AccountName(bot.Identity, identities)
			in.Identity = &account
			cfg.SkipIdentities = turbo.SkipAccounts(cfg.SkipIdentities, identities)
		}
	}
	supervisor, err := first(ctx, q, sqlSupervisor, bot.ID, bot.ID)
	if err != nil {
		return cfg, in, err
	}
	in.Supervisor = supervisor != nil
	effort, err := first(ctx, q, sqlLastEffort, bot.ID)
	if err != nil {
		return cfg, in, err
	}
	if effort != nil && *effort != cliDefault {
		in.RuntimeEffort = effort
	}
	return cfg, in, nil
}

func first(ctx context.Context, q db.CoreConn, query string, args ...any) (*string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var v string
	if err := rows.Scan(&v); err != nil {
		return nil, err
	}
	return &v, nil
}
