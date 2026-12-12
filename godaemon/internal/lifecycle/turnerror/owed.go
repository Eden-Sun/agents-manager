package turnerror

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

const owedRetryBackoff = 5 * time.Second

type owedMarks struct {
	mu    sync.Mutex
	marks map[ports.BotID]mark
}

func (o *owedMarks) get(bot ports.BotID) (mark, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	m, ok := o.marks[bot]
	return m, ok
}

func (o *owedMarks) owe(bot ports.BotID, m mark) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.marks[bot] = m
}

func (o *owedMarks) settled(bot ports.BotID, recorded mark) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if m, ok := o.marks[bot]; ok && sameIdentity(m.identity, recorded.identity) && m.at <= recorded.at {
		delete(o.marks, bot)
	}
}

func (o *owedMarks) backOff(bot ports.BotID, failed mark, until time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if m, ok := o.marks[bot]; ok && sameIdentity(m.identity, failed.identity) && m.at == failed.at {
		m.nextTry = until
		o.marks[bot] = m
	}
}

func (s *Marker) OwedLimitHit(ctx context.Context, bot db.Bot, identity *string) *quota.LimitHit {
	return s.owedLimitHit(ctx, bot, identity, false)
}

func (s *Marker) OwedLimitHitThrottled(ctx context.Context, bot db.Bot, identity *string) *quota.LimitHit {
	return s.owedLimitHit(ctx, bot, identity, true)
}

func (s *Marker) owedLimitHit(ctx context.Context, bot db.Bot, identity *string, throttle bool) *quota.LimitHit {
	m, ok := s.owed.get(bot.ID)
	if !ok {
		return nil
	}
	hit := m.hit()
	if s.expired(&hit) {
		s.owed.settled(bot.ID, m)
		return nil
	}
	if !(throttle && s.d.Clock.Now().Before(m.nextTry)) {
		_, err := s.record(ctx, bot.ID, m)
		if err == nil {
			slog.Info("an owed quota limit hit is now recorded", "bot", bot.ID)
			s.owed.settled(bot.ID, m)
			return nil
		}
		slog.Debug("an owed quota limit hit still cannot be recorded", "bot", bot.ID, "error", err)
		if throttle {
			s.owed.backOff(bot.ID, m, s.d.Clock.Now().Add(owedRetryBackoff))
		}
	}
	if !sameIdentity(m.identity, identity) {
		return nil
	}
	if !quota.LimitHitBlocksModel(&hit, runquota.RunningModel(ctx, s.d.DB, bot)) {
		return nil
	}
	return &hit
}
