package responder

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type QuotaKind int

const (
	QuotaUnknown QuotaKind = iota
	QuotaAvailable
	QuotaBlocked
)

type QuotaReading struct {
	Kind    QuotaKind
	ResetAt *string
}

func quotaKeyFor(ctx context.Context, s *db.CoreStore, src QuotaSource, bot db.Bot) *string {
	identity, err := src.BillingIdentity(ctx, bot)
	if err != nil || identity == nil {
		return nil
	}
	host := strictBotHost(ctx, s, bot.ID)
	if host == nil {
		return nil
	}
	key := quota.QuotaKey(*host, src.QuotaBaseForHost(ctx, *host, bot.Kind, identity))
	return &key
}

func SharedWindowReadingsComplete(q *quota.Quota, now time.Time, fiveHourExempt bool) bool {
	fiveKnown := q.UsableWindow(quota.FiveHour, now) != nil || fiveHourExempt || ((q.Source == "codex-app-server" || q.Source == quota.CodexRolloutSource) && q.FiveHour == nil)
	return fiveKnown && q.UsableWindow(quota.SevenDay, now) != nil
}

func earliest(ts []*string) *string {
	var best *string
	for _, t := range ts {
		if t != nil && (best == nil || CmpTS(*t, *best) < 0) {
			best = t
		}
	}
	return best
}

func QuotaState(ctx context.Context, d Deps, bot db.Bot) (QuotaReading, error) {
	if unwired(d.Store, d.Quota) {
		return QuotaReading{Kind: QuotaUnknown}, ErrUnwired
	}
	return QuotaStateOf(ctx, d.Store, d.Quota, bot), nil
}

func QuotaStateOf(ctx context.Context, s *db.CoreStore, src QuotaSource, bot db.Bot) QuotaReading {
	unknown := QuotaReading{Kind: QuotaUnknown}
	key := quotaKeyFor(ctx, s, src, bot)
	if key == nil {
		return unknown
	}
	model := src.RunningModel(ctx, bot)
	now := time.Now()
	raw, ok := src.Reading(*key)
	if !ok {
		return unknown
	}
	q := quota.PoolView(bot.Kind, model, &raw)
	if hit := q.LimitHit; hit != nil && !quota.LimitHitExpired(hit, now) && quota.LimitHitBlocksModel(hit, model) &&
		!(hit.Bucket != nil && *hit.Bucket == "five_hour" && src.NoFiveHour(*key)) {
		until := hit.Until
		if until == nil {
			var resets []*string
			for _, w := range []*quota.Window{q.FiveHour, q.SevenDay, q.Fable} {
				if w != nil {
					resets = append(resets, w.ResetsAt)
				}
			}
			until = earliest(resets)
		}
		return QuotaReading{Kind: QuotaBlocked, ResetAt: until}
	}
	var critical []*string
	blocked := false
	for _, b := range []quota.Bucket{quota.FiveHour, quota.SevenDay} {
		if b == quota.FiveHour && src.NoFiveHour(*key) {
			continue
		}
		if !q.Exhausted(b, now) {
			continue
		}
		if w := q.UsableWindow(b, now); w != nil {
			blocked = true
			critical = append(critical, w.ResetsAt)
		}
	}
	if blocked {
		return QuotaReading{Kind: QuotaBlocked, ResetAt: earliest(critical)}
	}
	if quota.ReadingIsStale(&q, src.Stale(*key), now) {
		return unknown
	}
	if SharedWindowReadingsComplete(&q, now, src.NoFiveHour(*key)) {
		return QuotaReading{Kind: QuotaAvailable}
	}
	return unknown
}
