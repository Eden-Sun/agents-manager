package relay

import (
	"context"
	"testing"
	"time"
)

func TestKeyedLocksSerializeOneKeyAndForgetIdleKeys(t *testing.T) {
	t.Parallel()
	l := NewLocks()
	unlock, ok := l.TryLock("a")
	if !ok {
		t.Fatal("first try must win")
	}
	if _, ok := l.TryLock("a"); ok {
		t.Fatal("second try on the same key must lose")
	}
	other, ok := l.TryLock("b")
	if !ok {
		t.Fatal("another key is independent")
	}
	other()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.Lock(ctx, "a"); err == nil {
		t.Fatal("Lock must honour the deadline while held")
	}
	done := make(chan struct{})
	go func() {
		u, err := l.Lock(context.Background(), "a")
		if err == nil {
			u()
		}
		close(done)
	}()
	time.Sleep(10 * time.Millisecond)
	unlock()
	unlock()
	<-done
	if n := l.size(); n != 0 {
		t.Fatalf("idle keys kept: %d", n)
	}
}
