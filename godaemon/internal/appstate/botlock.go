package appstate

import (
	"context"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type BotLocks struct {
	mu    sync.Mutex
	slots map[ports.BotID]*botSlot
}

type botSlot struct {
	lock *Mutex
	refs int
}

func NewBotLocks() *BotLocks {
	return &BotLocks{slots: make(map[ports.BotID]*botSlot)}
}

func (l *BotLocks) PortMode() ports.Mode { return ports.ModeLive }

func (l *BotLocks) LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	s := l.enter(bot)
	if err := s.lock.Lock(ctx); err != nil {
		l.leave(s)
		return nil, err
	}
	return l.guard(bot, s), nil
}

func (l *BotLocks) TryLockBot(bot ports.BotID) (ports.BotLockGuard, bool) {
	s := l.enter(bot)
	if !s.lock.TryLock() {
		l.leave(s)
		return nil, false
	}
	return l.guard(bot, s), true
}

func (l *BotLocks) LockBotsInOrder(ctx context.Context, ids []ports.BotID) (*BotLockSet, error) {
	sorted := slices.Clone(ids)
	sort.Strings(sorted)
	sorted = slices.Compact(sorted)
	set := &BotLockSet{ids: sorted}
	for _, id := range sorted {
		g, err := l.LockBot(ctx, id)
		if err != nil {
			set.Unlock()
			return nil, err
		}
		set.guards = append(set.guards, g)
	}
	return set, nil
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
		s = &botSlot{lock: NewMutex()}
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

func (l *BotLocks) guard(bot ports.BotID, s *botSlot) *botLockGuard {
	g := &botLockGuard{locks: l, bot: bot, slot: s}
	g.held.Store(true)
	return g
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
		g.slot.lock.Unlock()
		g.locks.leave(g.slot)
	})
}

type BotLockSet struct {
	ids    []ports.BotID
	guards []ports.BotLockGuard
	once   sync.Once
}

func (s *BotLockSet) BotIDs() []ports.BotID { return s.ids }

func (s *BotLockSet) Unlock() {
	s.once.Do(func() {
		for _, g := range s.guards {
			g.Unlock()
		}
	})
}
