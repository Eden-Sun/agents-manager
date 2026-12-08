package ports

import (
	"context"
	"slices"
	"sort"
	"sync"
)

func SortedBotIDs(ids []BotID) []BotID {
	out := slices.Clone(ids)
	sort.Strings(out)
	return slices.Compact(out)
}

func AcquireBotLocksInOrder(ctx context.Context, lock BotLock, ids []BotID) (BotLockSet, error) {
	sorted := SortedBotIDs(ids)
	guards := make([]BotLockGuard, 0, len(sorted))
	for _, id := range sorted {
		g, err := lock.LockBot(ctx, id)
		if err != nil {
			for _, held := range guards {
				held.Unlock()
			}
			return nil, err
		}
		guards = append(guards, g)
	}
	return newBotLockSet(sorted, guards), nil
}

type botLockSet struct {
	ids    []BotID
	guards map[BotID]BotLockGuard
	order  []BotLockGuard
	once   sync.Once
}

func newBotLockSet(ids []BotID, guards []BotLockGuard) *botLockSet {
	set := &botLockSet{ids: ids, guards: make(map[BotID]BotLockGuard, len(guards)), order: guards}
	for _, g := range guards {
		set.guards[g.BotID()] = g
	}
	return set
}

func (s *botLockSet) BotIDs() []BotID {
	return slices.Clone(s.ids)
}

func (s *botLockSet) Guard(bot BotID) (BotLockGuard, bool) {
	g, ok := s.guards[bot]
	return g, ok
}

func (s *botLockSet) Unlock() {
	s.once.Do(func() {
		for _, g := range s.order {
			g.Unlock()
		}
	})
}
