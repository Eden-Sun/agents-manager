package queue

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	withdrawalRecheck = 10 * time.Second
	readRetryCap      = 300 * time.Second
	soonerSlack       = time.Second
)

type retryTimer struct {
	generation uint64
	armed      ports.MonoTime
	delay      time.Duration
	replaced   chan struct{}
}

func (s *Service) ArmRetry(bot ports.BotID, delay time.Duration, fire func()) bool {
	generation, replaced, ok := s.registerTimer(bot, delay)
	if !ok {
		return false
	}
	timer := s.d.Clock.NewTimer(delay)
	s.d.Tasks.Go(context.Background(), "queue-retry", func(ctx context.Context) {
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-replaced:
		case <-timer.C():
			if s.takeTimer(bot, generation) {
				fire()
			}
		}
	})
	return true
}

func (s *Service) registerTimer(bot ports.BotID, delay time.Duration) (uint64, chan struct{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.timers[bot]
	if ok && delay+soonerSlack >= old.delay-s.d.Clock.Since(old.armed) {
		return 0, nil, false
	}
	if ok && old.replaced != nil {
		close(old.replaced)
	}
	s.timerSeq++
	replaced := make(chan struct{})
	s.timers[bot] = retryTimer{generation: s.timerSeq, armed: s.d.Clock.MonoNow(), delay: delay, replaced: replaced}
	return s.timerSeq, replaced, true
}

func (s *Service) takeTimer(bot ports.BotID, generation uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.timers[bot]; !ok || t.generation != generation {
		return false
	}
	delete(s.timers, bot)
	return true
}

func (s *Service) ScheduleFlushRetry(bot ports.BotID, delay time.Duration) {
	s.ArmRetry(bot, delay, func() { s.ScheduleFlushQueued(bot) })
}

func (s *Service) beginFlushWait(bot ports.BotID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flushWaiting[bot] {
		return false
	}
	s.flushWaiting[bot] = true
	return true
}

func (s *Service) endFlushWait(bot ports.BotID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.flushWaiting, bot)
}

func (s *Service) ScheduleFlushQueued(bot ports.BotID) {
	if !s.beginFlushWait(bot) {
		return
	}
	s.d.Tasks.Go(context.Background(), "queued-flush", func(ctx context.Context) {
		waiting := true
		defer func() {
			if waiting {
				s.endFlushWait(bot)
			}
		}()
		guard, err := s.d.Locks.LockBot(ctx, bot)
		s.endFlushWait(bot)
		waiting = false
		if err != nil {
			return
		}
		defer guard.Unlock()
		if err := s.FlushQueuedLocked(ctx, guard); err != nil {
			slog.Warn("queued prompt flush failed", "bot", bot, "error", err)
		}
	})
}

func (s *Service) readFailureCount(bot ports.BotID) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readFailures[bot]
}

func (s *Service) forgetReadFailures(bot ports.BotID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.readFailures, bot)
}

func (s *Service) countReadFailure(bot ports.BotID) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readFailures[bot] < ^uint32(0) {
		s.readFailures[bot]++
	}
	return s.readFailures[bot]
}

func (s *Service) scheduleReadFailureRetry(bot ports.BotID, base time.Duration) {
	shift := min(s.countReadFailure(bot)-1, 16)
	s.ScheduleFlushRetry(bot, min(base*(1<<shift), readRetryCap))
}

type PendingRetry struct {
	Bot  ports.BotID
	Left time.Duration
}

func (s *Service) PendingRetries(ctx context.Context) ([]PendingRetry, error) {
	soonest := map[ports.BotID]time.Duration{}
	now := s.d.Clock.Now()
	err := s.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT c.bot_id, COALESCE(t.next_flush_at, '1970-01-01T00:00:00Z')\n"+
			"           FROM turns t JOIN conversations c ON c.id = t.conversation_id\n"+
			"           LEFT JOIN bots b ON b.id=c.bot_id\n"+
			"          WHERE t.status = 'queued' AND (b.kind NOT IN "+kinds.APISQLList+" OR b.id IS NULL)")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var bot, at string
			if err := rows.Scan(db.StrictDests(&bot, &at)...); err != nil {
				return err
			}
			left, _ := until(at, now)
			left = max(left, 0)
			if prev, seen := soonest[bot]; !seen || left < prev {
				soonest[bot] = left
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	out := make([]PendingRetry, 0, len(soonest))
	for _, bot := range slices.Sorted(maps.Keys(soonest)) {
		out = append(out, PendingRetry{Bot: bot, Left: soonest[bot]})
	}
	return out, nil
}

func (s *Service) RearmRetriesWith(ctx context.Context, fire func(ports.BotID)) (int, error) {
	pending, err := s.PendingRetries(ctx)
	if err != nil {
		return 0, err
	}
	armed := 0
	for _, p := range pending {
		if s.ArmRetry(p.Bot, p.Left, func() { fire(p.Bot) }) {
			armed++
			slog.Info("re-armed a queued prompt retry after restart", "bot", p.Bot, "retry_in", p.Left)
		}
	}
	return armed, nil
}

func (s *Service) RearmRetries(ctx context.Context) (int, error) {
	return s.RearmRetriesWith(ctx, s.ScheduleFlushQueued)
}

func until(at string, now time.Time) (time.Duration, bool) {
	t, ok := rstime.ParseRFC3339(at)
	if !ok {
		return 0, false
	}
	secs, nanos := t.Split()
	return time.Unix(secs, int64(nanos)).Sub(now), true
}

func isoAt(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
