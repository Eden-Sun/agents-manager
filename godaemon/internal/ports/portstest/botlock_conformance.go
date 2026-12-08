package portstest

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func RunBotLockConformance(t *testing.T, newLock func() ports.BotLock) {
	t.Helper()
	t.Run("LockBotsInOrderSortsAndDedupes", func(t *testing.T) {
		l := newLock()
		set, err := l.LockBotsInOrder(context.Background(), []ports.BotID{"c", "a", "c", "b"})
		if err != nil {
			t.Fatalf("LockBotsInOrder: %v", err)
		}
		if got := set.BotIDs(); len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
			t.Fatalf("BotIDs = %v, want [a b c]", got)
		}
		for _, id := range []ports.BotID{"a", "b", "c"} {
			g, ok := set.Guard(id)
			if !ok || !g.Held() || g.BotID() != id {
				t.Fatalf("Guard(%s) = %v, %v", id, g, ok)
			}
			if _, ok := l.TryLockBot(id); ok {
				t.Fatalf("%s acquirable while the set holds it", id)
			}
		}
		if _, ok := set.Guard("z"); ok {
			t.Fatal("Guard returned a guard for a bot outside the set")
		}
		set.Unlock()
		set.Unlock()
		for _, id := range []ports.BotID{"a", "b", "c"} {
			g, ok := l.TryLockBot(id)
			if !ok {
				t.Fatalf("%s still held after set Unlock", id)
			}
			g.Unlock()
		}
	})
	t.Run("LockBotsInOrderEmpty", func(t *testing.T) {
		set, err := newLock().LockBotsInOrder(context.Background(), nil)
		if err != nil || len(set.BotIDs()) != 0 {
			t.Fatalf("empty set: ids=%v err=%v", set.BotIDs(), err)
		}
		set.Unlock()
	})
	t.Run("LockBotsInOrderFailureReleasesAcquired", func(t *testing.T) {
		l := newLock()
		holder, ok := l.TryLockBot("b")
		if !ok {
			t.Fatal("setup: could not hold b")
		}
		defer holder.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if set, err := l.LockBotsInOrder(ctx, []ports.BotID{"a", "b"}); err == nil || set != nil {
			t.Fatalf("LockBotsInOrder past a held bot: set=%v err=%v", set, err)
		}
		g, ok := l.TryLockBot("a")
		if !ok {
			t.Fatal("a left locked after a failed LockBotsInOrder")
		}
		g.Unlock()
	})
	t.Run("CancelledContextAcquiresNothing", func(t *testing.T) {
		l := newLock()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if set, err := l.LockBotsInOrder(ctx, []ports.BotID{"a"}); err == nil || set != nil {
			t.Fatalf("cancelled LockBotsInOrder: set=%v err=%v", set, err)
		}
		if g, ok := l.TryLockBot("a"); !ok {
			t.Fatal("a held after a cancelled LockBotsInOrder")
		} else {
			g.Unlock()
		}
	})
	t.Run("TryLockBotSkipsWhenHeld", func(t *testing.T) {
		l := newLock()
		g, ok := l.TryLockBot("a")
		if !ok || !g.Held() {
			t.Fatal("TryLockBot failed on a free bot")
		}
		if _, ok := l.TryLockBot("a"); ok {
			t.Fatal("TryLockBot acquired a held bot")
		}
		g.Unlock()
		if g2, ok := l.TryLockBot("a"); !ok {
			t.Fatal("TryLockBot failed after Unlock")
		} else {
			g2.Unlock()
		}
	})
}
