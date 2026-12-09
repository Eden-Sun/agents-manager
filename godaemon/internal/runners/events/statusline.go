package events

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type StatusProcessor interface {
	ProcessLocked(ctx context.Context, guard ports.BotLockGuard, body hookrecv.HookBody) error
}

type StatusLines struct {
	locks   ports.BotLock
	proc    StatusProcessor
	tasks   ports.BgTasks
	mu      sync.Mutex
	slots   map[string]hookrecv.HookBody
	spawned atomic.Int64
}

func NewStatusLines(locks ports.BotLock, proc StatusProcessor, tasks ports.BgTasks) *StatusLines {
	return &StatusLines{locks: locks, proc: proc, tasks: tasks, slots: map[string]hookrecv.HookBody{}}
}

func (s *StatusLines) Spawned() int64 { return s.spawned.Load() }

func (s *StatusLines) Submit(ctx context.Context, body hookrecv.HookBody) {
	s.mu.Lock()
	_, waiting := s.slots[body.BotID]
	s.slots[body.BotID] = body
	s.mu.Unlock()
	if waiting {
		return
	}
	s.spawned.Add(1)
	bot := body.BotID
	s.tasks.Go(ctx, "statusline", func(task context.Context) {
		guard, err := s.locks.LockBot(task, ports.BotID(bot))
		if err != nil {
			s.take(bot)
			return
		}
		defer guard.Unlock()
		latest, ok := s.take(bot)
		if !ok {
			return
		}
		if err := s.proc.ProcessLocked(task, guard, latest); err != nil {
			slog.Error("statusline processing failed", "error", err)
		}
	})
}

func (s *StatusLines) take(bot string) (hookrecv.HookBody, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.slots[bot]
	delete(s.slots, bot)
	return b, ok
}
