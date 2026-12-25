package quota

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type CoreReader interface {
	Read(func(db.CoreConn) error) error
}

type LimitClearer interface {
	ClearLimitHit(host, base string)
	ClearLimitHitIfOlderThan(host, base string, success time.Time) bool
}

type QuotaPushClearer interface {
	ClearQuota(quotaKey string)
}

type ClearedNoter interface {
	NoteCleared(ctx context.Context, botID string) error
}

type ClearDeps struct {
	DB     CoreReader
	Quotas LimitClearer
	Push   QuotaPushClearer
	Judge  ClearedNoter
	Ids    qm.Identities

	OnPhone func(bot string) bool
}

func (d ClearDeps) keyOf(ctx context.Context, bot db.Bot) (string, string, error) {
	var host, base string
	err := d.DB.Read(func(q db.CoreConn) error {
		h, err := db.BotHost(ctx, q, bot.ID)
		if err != nil {
			return err
		}
		identity, err := BillingIdentity(ctx, q, bot)
		if err != nil {
			return err
		}
		host = h
		base = qm.QuotaBaseForHost(d.Ids, h, bot.Kind, identity)
		return nil
	})
	return host, base, err
}

func ClearLimitHitForBot(ctx context.Context, d ClearDeps, bot db.Bot) error {
	host, base, err := d.keyOf(ctx, bot)
	if err != nil {
		return fmt.Errorf("bot %s 無法讀取主機或執行中的身份，撞限保留原樣：%w", bot.ID, err)
	}
	d.Quotas.ClearLimitHit(host, base)
	d.Push.ClearQuota(qm.QuotaKey(host, base))
	d.noteCleared(ctx, bot.ID)
	return nil
}

func (d ClearDeps) noteCleared(ctx context.Context, botID string) {
	if err := d.Judge.NoteCleared(ctx, botID); err != nil {
		slog.Warn("limit cleared: could not note the clear for the judge", "bot_id", botID, "error", err)
	}
}

func ClearLimitHitForBotIfOlderThan(ctx context.Context, d ClearDeps, bot db.Bot, success time.Time) (bool, error) {
	if d.OnPhone != nil && d.OnPhone(bot.ID) {
		return false, nil
	}
	host, base, err := d.keyOf(ctx, bot)
	if err != nil {
		return false, fmt.Errorf("bot %s 無法讀取主機或執行中的身份，撞限保留原樣：%w", bot.ID, err)
	}
	if !d.Quotas.ClearLimitHitIfOlderThan(host, base, success) {
		return false, nil
	}
	d.Push.ClearQuota(qm.QuotaKey(host, base))
	d.noteCleared(ctx, bot.ID)
	return true, nil
}
