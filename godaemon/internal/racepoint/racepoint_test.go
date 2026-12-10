package racepoint

import (
	"context"
	"testing"
	"time"
)

func TestAnArmedPointRunsOnceForItsOwnKey(t *testing.T) {
	ctx, h := With(context.Background())
	n := 0
	h.Arm("p", "a", func(context.Context) { n++ })
	Hit(ctx, "p", "b")
	Hit(ctx, "q", "a")
	if n != 0 {
		t.Fatal("another key or point must not fire it")
	}
	Hit(ctx, "p", "a")
	Hit(ctx, "p", "a")
	if n != 1 || h.Hits("p", "a") != 2 || h.Hits("p", "b") != 1 {
		t.Fatalf("n=%d hits=%d", n, h.Hits("p", "a"))
	}
}

func TestAContextWithoutHooksIsANoOp(t *testing.T) {
	Hit(context.Background(), "p", "a")
	if testing.AllocsPerRun(100, func() { Hit(context.Background(), "p", "a") }) != 0 {
		t.Fatal("the production path must not allocate")
	}
}

func TestHooksAreScopedToTheirContext(t *testing.T) {
	ctxA, a := With(context.Background())
	ctxB, _ := With(context.Background())
	fired := false
	a.Arm("p", "k", func(context.Context) { fired = true })
	Hit(ctxB, "p", "k")
	if fired {
		t.Fatal("a parallel test's context must not fire it")
	}
	Hit(context.WithoutCancel(ctxA), "p", "k")
	if !fired {
		t.Fatal("detached work keeps the hooks")
	}
}

func TestAGateHoldsUntilReleased(t *testing.T) {
	ctx, h := With(context.Background())
	g := NewGate()
	h.Arm("p", "k", g.Hold)
	done := make(chan struct{})
	go func() { Hit(ctx, "p", "k"); close(done) }()
	<-g.Reached()
	select {
	case <-done:
		t.Fatal("must hold")
	case <-time.After(20 * time.Millisecond):
	}
	g.Release()
	<-done
}
