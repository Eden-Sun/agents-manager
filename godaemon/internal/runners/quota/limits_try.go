package quota

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type TryDeps struct {
	DB          CoreReader
	Ids         qm.Identities
	Quotas      QuotaReader
	Owed        func(ctx context.Context, bot db.Bot, identity *string) *qm.LimitHit
	NoFiveHour  func(key string) bool
	LetsThrough func(botID string, bucket *string, now time.Time) bool
	Now         func() time.Time
}

func ignoresHit(key string, hit *qm.LimitHit, noFiveHour func(string) bool) bool {
	return hit.Bucket != nil && *hit.Bucket == "five_hour" && noFiveHour != nil && noFiveHour(key)
}

func TryLimitHitForBot(ctx context.Context, d TryDeps, bot db.Bot) (*qm.LimitHit, error) {
	var run *db.Run
	if err := d.DB.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, bot.ID)
		return err
	}); err != nil {
		return nil, err
	}
	identity := IdentityForRun(bot, run)
	now := d.Now()
	var hit *qm.LimitHit
	if d.Owed != nil {
		hit = d.Owed(ctx, bot, identity)
	}
	if hit == nil {
		var host string
		if err := d.DB.Read(func(q db.CoreConn) (err error) {
			host, err = db.BotHost(ctx, q, bot.ID)
			return err
		}); err != nil {
			return nil, err
		}
		key := KeyForBot(d.Ids, host, bot, identity)
		quotas := map[string]qm.Quota{}
		if q, ok := d.Quotas.Get(key); ok {
			quotas[key] = q
		}
		hit = PickLimitHit(nil, []string{key}, ModelOfRun(bot, run), quotas, now)
		if hit != nil && ignoresHit(key, hit, d.NoFiveHour) {
			hit = nil
		}
	}
	if hit != nil && d.LetsThrough != nil && d.LetsThrough(bot.ID, hit.Bucket, now) {
		return nil, nil
	}
	return hit, nil
}
