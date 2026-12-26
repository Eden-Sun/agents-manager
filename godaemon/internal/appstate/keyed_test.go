package appstate

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestKeyedMutexSerializesWaitersAndCleansUp(t *testing.T) {
	t.Parallel()
	km := NewKeyedMutex[string]()
	u1 := km.Lock("p1")
	if km.Len() != 1 {
		t.Fatalf("len = %d, want 1", km.Len())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancelErr := make(chan error, 1)
	go func() {
		_, err := km.LockContext(ctx, "p1")
		cancelErr <- err
	}()
	time.Sleep(15 * time.Millisecond)
	cancel()
	if err := <-cancelErr; err == nil {
		t.Fatal("cancelled waiter must fail")
	}

	entered := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		u2 := km.Lock("p1")
		close(entered)
		u2()
	}()
	select {
	case <-entered:
		t.Fatal("waiter entered while holder still held lock")
	case <-time.After(25 * time.Millisecond):
	}
	u1()
	u1()
	<-done
	if km.Len() != 0 {
		t.Fatalf("len after last release = %d, want 0", km.Len())
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u := km.Lock("p2")
			u()
		}()
	}
	wg.Wait()
	if km.Len() != 0 {
		t.Fatalf("len after concurrent cycle = %d, want 0", km.Len())
	}
}
