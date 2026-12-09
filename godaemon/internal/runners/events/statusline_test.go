package events

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type recordingStatus struct {
	mu   sync.Mutex
	seen []string
	fail error
}

func (r *recordingStatus) ProcessLocked(_ context.Context, guard ports.BotLockGuard, body hookrecv.HookBody) error {
	if !guard.Held() || string(guard.BotID()) != body.BotID {
		return context.Canceled
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	model, _ := body.Payload.(map[string]any)["model"].(string)
	r.seen = append(r.seen, model)
	return r.fail
}

func statusBody(bot, model string) hookrecv.HookBody {
	return hookrecv.HookBody{BotID: bot, Provider: "claude", Payload: map[string]any{"hook_event_name": "StatusLine", "model": model}}
}

func TestStatusLinesQueuedBehindABusyBotLockAreCoalesced(t *testing.T) {
	locks := appstate.NewBotLocks()
	proc := &recordingStatus{}
	bg := appstate.NewBackground()
	s := NewStatusLines(locks, proc, bg)
	ctx := context.Background()

	held, err := locks.LockBot(ctx, "flood")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		s.Submit(ctx, statusBody("flood", fmt.Sprintf("model-%d", i)))
	}
	if got := s.Spawned(); got > 2 {
		t.Fatalf("spawned = %d; want at most 2 while the lock is busy", got)
	}
	held.Unlock()
	bg.Wait()
	if len(proc.seen) != 1 || proc.seen[0] != "model-49" {
		t.Fatalf("processed = %v; want only the newest status line", proc.seen)
	}
}

func TestStatusLineSlotIsFreedWhenTheLockCannotBeTaken(t *testing.T) {
	locks := appstate.NewBotLocks()
	proc := &recordingStatus{}
	bg := appstate.NewBackground()
	s := NewStatusLines(locks, proc, bg)

	cancelled, cancel := context.WithCancel(context.Background())
	held, err := locks.LockBot(context.Background(), "gone")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	s.Submit(cancelled, statusBody("gone", "first"))
	bg.Wait()
	held.Unlock()

	s.Submit(context.Background(), statusBody("gone", "second"))
	bg.Wait()
	if s.Spawned() != 2 {
		t.Fatalf("spawned = %d; want 2 (the freed slot must let the next line start a task)", s.Spawned())
	}
	if len(proc.seen) != 1 || proc.seen[0] != "second" {
		t.Fatalf("processed = %v; want [second]", proc.seen)
	}
}

func TestStatusLinesOfDifferentBotsAreNotCoalesced(t *testing.T) {
	locks := appstate.NewBotLocks()
	proc := &recordingStatus{}
	bg := appstate.NewBackground()
	s := NewStatusLines(locks, proc, bg)
	s.Submit(context.Background(), statusBody("a", "one"))
	s.Submit(context.Background(), statusBody("b", "two"))
	bg.Wait()
	if s.Spawned() != 2 || len(proc.seen) != 2 {
		t.Fatalf("spawned = %d, processed = %v; want both bots handled", s.Spawned(), proc.seen)
	}
}
