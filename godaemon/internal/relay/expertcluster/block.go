package expertcluster

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type judgeInput struct {
	host string
	bot  db.Bot
	run  *db.Run
}

type verdict struct {
	key   string
	model *string
	drop  string
}

func (d *Deps) rules(ctx context.Context) []config.ExecutorRuleCfg {
	if d.Rules == nil {
		return nil
	}
	return d.Rules(ctx)
}

func (d *Deps) account(ctx context.Context, in judgeInput) rq.Account {
	if d.Hold != nil {
		hold, err := d.Hold()
		if err == nil {
			var account rq.Account
			if account, err = rq.AccountForBot(ctx, hold, in.bot); err == nil {
				return account
			}
		}
		slog.Warn("cannot read the account of a bot; picking by its configured one", "bot", in.bot.ID, "error", err)
	}
	return rq.Account{
		Key:   qm.QuotaKey(in.host, qm.QuotaBaseForHost(d.Identities, in.host, in.bot.Kind, rq.IdentityForRun(in.bot, in.run))),
		Model: rq.RunningModel(ctx, d.Store, in.bot),
	}
}

func (d *Deps) judge(ctx context.Context, in judgeInput, rules []config.ExecutorRuleCfg) verdict {
	account := d.account(ctx, in)
	model := deref(account.Model)
	block := pickrules.BlockInput{
		Kind: in.bot.Kind, Model: model, Hit: account.Hit, NoFiveHour: d.FiveHour.NoFiveHour(account.Key),
		Rule: pickrules.RuleFor(rules, account.Key, in.bot.Kind, model), Now: d.now(),
	}
	if quota, ok := d.Quotas.Get(account.Key); ok {
		block.Quota = &quota
	}
	if d.Safety != nil {
		block.SafetyUntil = d.Safety.Until(account.Key, pickrules.PoolFor(in.bot.Kind, model))
	}
	return verdict{key: account.Key, model: account.Model, drop: pickrules.Block(block)}
}
