package delivery

import (
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const MaxTypingBlock = 60 * time.Second

type TypingTracker struct {
	mu     sync.Mutex
	now    func() time.Time
	active map[ports.BotID]*typingSpan
}

type typingSpan struct {
	turnID    ports.TurnID
	startedAt time.Time
}

func (s *typingSpan) blocks(now time.Time) bool { return now.Sub(s.startedAt) < MaxTypingBlock }

func NewTypingTracker(now func() time.Time) *TypingTracker {
	return &TypingTracker{now: now, active: map[ports.BotID]*typingSpan{}}
}

func (t *TypingTracker) Begin(bot ports.BotID, turn ports.TurnID) (end func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if outer := t.active[bot]; outer != nil {
		outer.turnID, outer.startedAt = turn, t.now()
		return func() {}
	}
	span := &typingSpan{turnID: turn, startedAt: t.now()}
	t.active[bot] = span
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.active[bot] == span {
			delete(t.active, bot)
		}
	}
}

func (t *TypingTracker) Restart(bot ports.BotID) (lapsed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	span := t.active[bot]
	if span == nil {
		return false
	}
	now := t.now()
	lapsed = !span.blocks(now)
	span.startedAt = now
	return lapsed
}

func (t *TypingTracker) Active(bot ports.BotID) (ports.TurnID, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if span := t.active[bot]; span != nil && span.blocks(t.now()) {
		return span.turnID, true
	}
	return "", false
}

func (t *TypingTracker) WhileQuiet(exclude *ports.BotID, take func() error) (quiet bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	for bot, span := range t.active {
		if (exclude == nil || bot != *exclude) && span.blocks(now) {
			return false, nil
		}
	}
	return true, take()
}
