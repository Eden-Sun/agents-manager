package quota

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo/turbostate"
)

type OwedLimits interface {
	OwedLimitHit(ctx context.Context, bot db.Bot, identity *string) *qm.LimitHit
	OwedLimitHitThrottled(ctx context.Context, bot db.Bot, identity *string) *qm.LimitHit
}

type HitReader interface {
	QuotaReader
	IgnoresHit(key string, hit *qm.LimitHit) bool
}

type HoldDeps struct {
	DB         CoreReader
	Quotas     HitReader
	Owed       OwedLimits
	Ids        qm.Identities
	Identities func(ctx context.Context, host string) []qm.IdentityCfg
	Now        func() time.Time
}

func RunningModel(ctx context.Context, d CoreReader, bot db.Bot) *string {
	var run *db.Run
	if err := d.Read(func(q db.CoreConn) (err error) {
		if run, err = db.ActiveRun(ctx, q, bot.ID); err != nil {
			return err
		}
		bot, err = nextModel(ctx, q, bot, run)
		return err
	}); err != nil {
		slog.Warn("cannot read the running model; treating it as unknown", "bot", bot.ID, "error", err)
		return nil
	}
	return ModelOfRun(bot, run)
}

func nextModel(ctx context.Context, q db.CoreConn, bot db.Bot, run *db.Run) (db.Bot, error) {
	if run != nil && run.State != "starting" {
		return bot, nil
	}
	decision, err := turbostate.Resolve(ctx, q, bot)
	if err != nil {
		return bot, err
	}
	return turbostate.Apply(bot, decision), nil
}

func (d HoldDeps) pick(key string, owed *qm.LimitHit, model *string) *qm.LimitHit {
	quotas := map[string]qm.Quota{}
	if owed == nil {
		if q, ok := d.Quotas.Get(key); ok {
			quotas[key] = q
		}
	}
	return PickLimitHit(owed, []string{key}, model, quotas, d.Now(), d.Quotas.IgnoresHit)
}

func museAPIBot(bot db.Bot) bool {
	if bot.Model == nil {
		return false
	}
	if bot.Kind == muse.Kind && muse.IsAPIModel(*bot.Model) {
		return true
	}
	return muse.IsMetaClaudeBot(bot.Kind, *bot.Model)
}

type Account struct {
	Key   string
	Model *string
	Hit   *qm.LimitHit
}

func AccountForPick(ctx context.Context, d HoldDeps, bot db.Bot) (Account, error) {
	return accountForBot(ctx, d, bot, d.Owed.OwedLimitHitThrottled, museAPIBot(bot) || kinds.IsAPI(bot.Kind))
}

func accountForBot(ctx context.Context, d HoldDeps, bot db.Bot, owed func(context.Context, db.Bot, *string) *qm.LimitHit, exempt bool) (Account, error) {
	var identity *string
	var host string
	if err := d.DB.Read(func(q db.CoreConn) (err error) {
		if identity, err = BillingIdentity(ctx, q, bot); err != nil {
			return err
		}
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return Account{}, err
	}
	out := Account{Key: KeyForBot(d.Ids, host, bot, identity), Model: RunningModel(ctx, d.DB, bot)}
	if exempt {
		return out, nil
	}
	if out.Hit = owed(ctx, bot, identity); out.Hit == nil {
		out.Hit = d.pick(out.Key, nil, out.Model)
	}
	return out, nil
}

func TryLimitHitForBot(ctx context.Context, d HoldDeps, bot db.Bot) (*qm.LimitHit, error) {
	if museAPIBot(bot) {
		return nil, nil
	}
	account, err := accountForBot(ctx, d, bot, d.Owed.OwedLimitHit, false)
	return account.Hit, err
}

func LimitHitsForBots(ctx context.Context, d HoldDeps, bots []db.Bot) []*qm.LimitHit {
	out := make([]*qm.LimitHit, len(bots))
	var runs map[string]db.Run
	if err := d.DB.Read(func(q db.CoreConn) (err error) {
		runs, err = ActiveRunsByBot(ctx, q)
		return err
	}); err != nil {
		slog.Debug("cannot read the active runs; no limit hits in the snapshot", "error", err)
		return out
	}
	var hostOf map[string]string
	if err := d.DB.Read(func(q db.CoreConn) (err error) {
		hostOf, err = BotHosts(ctx, q)
		return err
	}); err != nil {
		slog.Debug("cannot read the hosts of the bots; no limit hits in the snapshot", "error", err)
		return out
	}
	identities := map[string][]qm.IdentityCfg{}
	for _, host := range hostOf {
		if _, ok := identities[host]; !ok {
			identities[host] = d.Identities(ctx, host)
		}
	}
	for i, bot := range bots {
		if museAPIBot(bot) {
			continue
		}
		var run *db.Run
		if r, ok := runs[bot.ID]; ok {
			run = &r
		}
		identity := IdentityForRun(bot, run)
		owed := d.Owed.OwedLimitHitThrottled(ctx, bot, identity)
		host, ok := hostOf[bot.ID]
		if !ok {
			host = hosts.LocalHost
		}
		key := qm.QuotaKey(host, BaseFromIdentities(bot.Kind, identity, identities[host]))
		next := bot
		if err := d.DB.Read(func(q db.CoreConn) (err error) {
			next, err = nextModel(ctx, q, bot, run)
			return err
		}); err != nil {
			slog.Debug("cannot resolve the next model of a bot; using the configured one", "bot", bot.ID, "error", err)
			next = bot
		}
		out[i] = d.pick(key, owed, ModelOfRun(next, run))
	}
	return out
}
