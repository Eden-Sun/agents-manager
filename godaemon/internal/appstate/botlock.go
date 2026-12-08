package appstate

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type BotLocks struct {
	mu    sync.Mutex
	slots map[ports.BotID]*botSlot
}

type botSlot struct {
	sem  chan struct{}
	refs int
}

func NewBotLocks() *BotLocks {
	return &BotLocks{slots: make(map[ports.BotID]*botSlot)}
}

func (l *BotLocks) PortMode() ports.Mode { return ports.ModeLive }

func (l *BotLocks) LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	if err := ctx.Err(); err != nil {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	s := l.enter(bot)
	select {
	case s.sem <- struct{}{}:
		g := &botLockGuard{locks: l, bot: bot, slot: s}
		g.held.Store(true)
		return g, nil
	case <-ctx.Done():
		l.leave(s)
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, ctx.Err().Error(), ctx.Err())
	}
}

func (l *BotLocks) Retain(live []ports.BotID) {
	keep := make(map[ports.BotID]struct{}, len(live))
	for _, id := range live {
		keep[id] = struct{}{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, s := range l.slots {
		if _, ok := keep[id]; !ok && s.refs == 0 {
			delete(l.slots, id)
		}
	}
}

func (l *BotLocks) enter(bot ports.BotID) *botSlot {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.slots[bot]
	if !ok {
		s = &botSlot{sem: make(chan struct{}, 1)}
		l.slots[bot] = s
	}
	s.refs++
	return s
}

func (l *BotLocks) leave(s *botSlot) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s.refs--
}

type botLockGuard struct {
	locks *BotLocks
	bot   ports.BotID
	slot  *botSlot
	held  atomic.Bool
	once  sync.Once
}

func (g *botLockGuard) BotID() ports.BotID { return g.bot }

func (g *botLockGuard) Held() bool { return g.held.Load() }

func (g *botLockGuard) Unlock() {
	g.once.Do(func() {
		g.held.Store(false)
		<-g.slot.sem
		g.locks.leave(g.slot)
	})
}
