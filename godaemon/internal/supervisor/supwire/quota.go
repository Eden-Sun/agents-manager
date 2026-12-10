package supwire

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type Quota struct{ src Sources }

func NewQuota(src Sources) *Quota { return &Quota{src: src} }

func (a *Quota) liveBot(ctx context.Context, botID ports.BotID) (*db.Bot, error) {
	bot, err := a.src.bot(ctx, botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "bot not found: " + botID}
	}
	return bot, nil
}

func (a *Quota) TryLimitHitForBot(ctx context.Context, botID ports.BotID) (*qm.LimitHit, error) {
	bq, err := a.src.botQuota()
	if err != nil {
		return nil, err
	}
	bot, err := a.liveBot(ctx, botID)
	if err != nil {
		return nil, err
	}
	return bq.TryLimitHitForBot(ctx, *bot)
}

func (a *Quota) NextResetForBot(ctx context.Context, botID ports.BotID) (*string, error) {
	qs, err := a.src.quotaStore()
	if err != nil {
		return nil, err
	}
	ids, err := a.src.identities()
	if err != nil {
		return nil, err
	}
	bot, err := a.liveBot(ctx, botID)
	if err != nil {
		return nil, err
	}
	var out *string
	err = a.src.Store.Read(func(q db.CoreConn) error {
		var err error
		out, err = rq.NextResetForBot(ctx, q, qs, ids, *bot, a.now())
		return err
	})
	if err != nil {
		slog.Warn("cannot read the next quota reset for the bot; treating it as unknown", "bot", botID, "error", err)
		return nil, nil
	}
	return out, nil
}

func (a *Quota) now() time.Time {
	if a.src.Clock != nil {
		return a.src.Clock.Now()
	}
	return time.Now()
}

func (a *Quota) BillingIdentity(ctx context.Context, botID ports.BotID) (*string, error) {
	bq, err := a.src.botQuota()
	if err != nil {
		return nil, err
	}
	bot, err := a.liveBot(ctx, botID)
	if err != nil {
		return nil, err
	}
	return bq.BillingIdentity(ctx, *bot)
}

func (a *Quota) QuotaBaseForHost(ctx context.Context, host ports.HostID, kind string, identity *string) (string, error) {
	bq, err := a.src.botQuota()
	if err != nil {
		return "", err
	}
	return bq.QuotaBaseForHost(ctx, host, kind, identity), nil
}

func (a *Quota) SeedLimitHit(_ context.Context, host ports.HostID, base, until, message string, bucket *string) (bool, error) {
	qs, err := a.src.quotaStore()
	if err != nil {
		return false, err
	}
	return qs.SeedLimitHit(host, base, until, message, bucket), nil
}

func (a *Quota) RunningModel(ctx context.Context, botID ports.BotID) (*string, error) {
	bq, err := a.src.botQuota()
	if err != nil {
		return nil, err
	}
	bot, err := a.liveBot(ctx, botID)
	if err != nil {
		return nil, err
	}
	return bq.RunningModel(ctx, *bot), nil
}

func (a *Quota) LimitClearedSince(ctx context.Context, botID ports.BotID, since time.Time) (bool, error) {
	bq, err := a.src.botQuota()
	if err != nil {
		return false, err
	}
	bot, err := a.liveBot(ctx, botID)
	if err != nil {
		return false, err
	}
	return bq.LimitClearedSince(ctx, *bot, since), nil
}

func (a *Quota) QuotaReading(_ context.Context, key ports.QuotaKey) (*qm.Quota, error) {
	qs, err := a.src.quotaStore()
	if err != nil {
		return nil, err
	}
	q, ok := qs.Get(key)
	if !ok {
		return nil, nil
	}
	return &q, nil
}

func (a *Quota) QuotaRecentlyHeld(botID ports.BotID) bool {
	q, err := a.src.queue()
	if err != nil {
		return false
	}
	return q.RecentlyHeld(botID)
}

func (a *Quota) QuotaStale(key ports.QuotaKey) bool {
	qs, err := a.src.quotaStore()
	if err != nil {
		return true
	}
	return qs.IsStale(key)
}
