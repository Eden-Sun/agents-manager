package turnerror

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const museHitCap = quota.FiveHourLen

func (s *Marker) MarkMuseLimitHit(ctx context.Context, bot db.Bot, line string) error {
	if bot.Kind != muse.Kind || (bot.Model != nil && muse.IsAPIModel(*bot.Model)) {
		return nil
	}
	if _, ok := classify.MuseQuotaRefusal(line); !ok {
		return nil
	}
	_, err := s.markLimitHit(ctx, bot, line, banner{kind: bannerMuse})
	return err
}

func museUntil(line, at string) *string {
	seen, ok := quota.ParseUTC(at)
	if !ok {
		return nil
	}
	resets, _ := classify.MuseQuotaRefusal(line)
	if until, ok := quota.ParseUTC(resets); ok && until.After(seen) {
		return some(iso(until), true)
	}
	return some(iso(seen.Add(museHitCap)), true)
}

func museWindow(q *ports.QuotaSnapshot, line string) (*ports.Window, *string) {
	resets, _ := classify.MuseQuotaRefusal(line)
	until, ok := quota.ParseUTC(resets)
	if !ok {
		return nil, nil
	}
	same := func(w *ports.Window) bool {
		if w == nil || w.ResetsAt == nil {
			return false
		}
		r, ok := quota.ParseUTC(*w.ResetsAt)
		return ok && quota.SameWindow(until, r)
	}
	switch {
	case same(q.SevenDay):
		return q.SevenDay, some("seven_day", true)
	case same(q.FiveHour):
		return q.FiveHour, some("five_hour", true)
	}
	return nil, nil
}

func (s *Marker) recordMuse(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, q, err := s.load(ctx, host, muse.Kind, m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	hit := m.hit()
	if old := s.standing(q); old != nil && (old.Message == hit.Message || !laterUntil(hit.Until, old.Until)) {
		return *old, nil
	}
	if q == nil {
		q = newSnapshot(host, "muse-limit-hit", m.identity)
	}
	if w, bucket := museWindow(q, m.line); w != nil {
		at := m.at
		w.UsedPct, w.ObservedAt, hit.Bucket = 100, &at, bucket
	}
	return hit, s.store(ctx, key, *q, hit)
}
