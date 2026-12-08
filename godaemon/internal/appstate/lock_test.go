package appstate

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestTryLockBotSkipsWhenHeld(t *testing.T) {
	l := NewBotLocks()
	g := lockOrFail(t, l, "a")
	if _, ok := l.TryLockBot("a"); ok {
		t.Fatal("TryLockBot acquired a held bot")
	}
	if s := l.slots["a"]; s.refs != 1 {
		t.Fatalf("refs after skipped TryLockBot = %d, want 1", s.refs)
	}
	g.Unlock()
	tg, ok := l.TryLockBot("a")
	if !ok || !tg.Held() {
		t.Fatal("TryLockBot failed on a free bot")
	}
	tg.Unlock()
}

func TestLockBotsInOrderSortsDedupesAndReleasesOnCancel(t *testing.T) {
	l := NewBotLocks()
	set, err := l.LockBotsInOrder(context.Background(), []ports.BotID{"c", "a", "c", "b"})
	if err != nil {
		t.Fatalf("LockBotsInOrder: %v", err)
	}
	if got := set.BotIDs(); len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("BotIDs = %v, want [a b c]", got)
	}
	for _, id := range []ports.BotID{"a", "b", "c"} {
		if _, ok := l.TryLockBot(id); ok {
			t.Fatalf("%s not held by the set", id)
		}
	}
	set.Unlock()
	set.Unlock()
	for _, id := range []ports.BotID{"a", "b", "c"} {
		g, ok := l.TryLockBot(id)
		if !ok {
			t.Fatalf("%s still held after Unlock", id)
		}
		g.Unlock()
	}

	holder := lockOrFail(t, l, "b")
	defer holder.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.LockBotsInOrder(ctx, []ports.BotID{"a", "b"}); err == nil {
		t.Fatal("LockBotsInOrder got past a held bot")
	}
	g, ok := l.TryLockBot("a")
	if !ok {
		t.Fatal("bot a left locked after a cancelled LockBotsInOrder")
	}
	g.Unlock()
}

func TestDefaultSyncMutexHonoursContext(t *testing.T) {
	m := NewMutex()
	if err := m.Lock(context.Background()); err != nil {
		t.Fatalf("Lock: %v", err)
	}
	if m.TryLock() {
		t.Fatal("TryLock succeeded while held")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := m.Lock(ctx); err == nil {
		t.Fatal("Lock ignored a deadline")
	}
	m.Unlock()
	if !m.TryLock() {
		t.Fatal("TryLock failed after Unlock")
	}
	m.Unlock()
}
