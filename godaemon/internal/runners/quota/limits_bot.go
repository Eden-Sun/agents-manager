package quota

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type QuotaReader interface {
	Get(key string) (qm.Quota, bool)
}

type ClearedReader interface {
	LimitClearedSince(keys []string, since time.Time) bool
}

func IdentityForRun(bot db.Bot, run *db.Run) *string {
	if run != nil && run.RuntimeIdentity != nil {
		v := strings.TrimSpace(*run.RuntimeIdentity)
		if v == "" {
			return nil
		}
		return &v
	}
	if bot.Identity == nil {
		return nil
	}
	v := strings.TrimSpace(*bot.Identity)
	if v == "" {
		return nil
	}
	return &v
}

func BillingIdentity(ctx context.Context, q db.CoreConn, bot db.Bot) (*string, error) {
	run, err := db.ActiveRun(ctx, q, bot.ID)
	if err != nil {
		return nil, err
	}
	return IdentityForRun(bot, run), nil
}

func KeyForBot(ids qm.Identities, host string, bot db.Bot, identity *string) string {
	return qm.QuotaKey(host, qm.QuotaBaseForHost(ids, host, bot.Kind, identity))
}

func NextResetForBot(ctx context.Context, q db.CoreConn, quotas QuotaReader, ids qm.Identities, bot db.Bot, now time.Time) (*string, error) {
	host, err := db.BotHost(ctx, q, bot.ID)
	if err != nil {
		return nil, err
	}
	identity, err := BillingIdentity(ctx, q, bot)
	if err != nil {
		return nil, err
	}
	entry, ok := quotas.Get(KeyForBot(ids, host, bot, identity))
	if !ok {
		return nil, nil
	}
	var best *time.Time
	for _, w := range []*qm.Window{entry.FiveHour, entry.SevenDay} {
		if w == nil || w.ResetsAt == nil {
			continue
		}
		t, ok := qm.ParseUTC(*w.ResetsAt)
		if !ok || !t.After(now) {
			continue
		}
		if best == nil || t.Before(*best) {
			best = &t
		}
	}
	if best == nil {
		return nil, nil
	}
	s := best.UTC().Format("2006-01-02T15:04:05.000Z")
	return &s, nil
}

func LimitClearedSince(ctx context.Context, q db.CoreConn, cleared ClearedReader, ids qm.Identities, bot db.Bot, since time.Time) (bool, error) {
	host, err := db.BotHost(ctx, q, bot.ID)
	if err != nil {
		return false, err
	}
	identity, err := BillingIdentity(ctx, q, bot)
	if err != nil {
		return false, err
	}
	return cleared.LimitClearedSince([]string{KeyForBot(ids, host, bot, identity)}, since), nil
}
