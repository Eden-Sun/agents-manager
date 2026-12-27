package main

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keepwarm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type idleCompactQuota struct{ c *core }

var _ keepwarm.QuotaGate = idleCompactQuota{}

func (g idleCompactQuota) QuotaUsedUp(ctx context.Context, bot db.Bot, run db.Run) (bool, error) {
	var host string
	if err := g.c.store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return false, err
	}
	readings := apiRelayQuota(g)
	key := quota.QuotaKey(host, quota.QuotaBaseForHost(readings, host, bot.Kind, rq.IdentityForRun(bot, &run)))
	reading, ok := readings.Get(key)
	if !ok {
		return false, nil
	}
	return quotaUsedUp(reading, readings.NoFiveHour(key), bot.Model, g.c.rt.Clock.Now()), nil
}

func quotaUsedUp(reading quota.Quota, noFiveHour bool, model *string, now time.Time) bool {
	if hit := reading.LimitHit; hit != nil && !quota.LimitHitExpired(hit, now) && quota.LimitHitBlocksModel(hit, model) {
		return true
	}
	return (!noFiveHour && reading.Exhausted(quota.FiveHour, now)) || reading.Exhausted(quota.SevenDay, now)
}
