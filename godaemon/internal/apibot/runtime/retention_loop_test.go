package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func startRetentionLoop(t *testing.T, g *retentionRig, ctx context.Context) (*portstest.FakeClock, <-chan struct{}) {
	t.Helper()
	clock := portstest.NewFakeClock(1_700_000_000_000)
	loop := &Retention{Runtime: g.rt, Store: g.store, Locks: g.locks, Clock: clock}
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop.Loop(ctx)
	}()
	return clock, done
}

func joinRetentionLoop(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the retention loop must return when its context ends")
	}
}

func TestR2HourlyTickerScansOnlyAfterFirstHour(t *testing.T) {
	t.Parallel()
	g := retentionBase(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock, done := startRetentionLoop(t, g, ctx)
	clock.BlockUntilWaiters(1)
	clock.Advance(3599 * time.Second)
	if g.sessions() != "1" {
		t.Fatal("nothing may be pruned before the first full hour")
	}
	clock.Advance(time.Second)
	clock.BlockUntilWaiters(1)
	if g.sessions() != "0" {
		t.Fatal("the first scan must run once the hour is up")
	}
	cancel()
	joinRetentionLoop(t, done)
}

func TestRetentionLoopStopsWithItsContextWithoutScanning(t *testing.T) {
	t.Parallel()
	g := retentionBase(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, done := startRetentionLoop(t, g, ctx)
	joinRetentionLoop(t, done)
	if g.sessions() != "1" {
		t.Fatal("a cancelled loop must not scan")
	}
}

func TestRetentionTickRetriesAfterStorageIsRepaired(t *testing.T) {
	t.Parallel()
	g := retentionBase(t, 1)
	loop := &Retention{Runtime: g.rt, Store: g.store, Locks: g.locks, Clock: portstest.NewFakeClock(1_700_000_000_000)}
	g.ddl("ALTER TABLE messages RENAME TO r2_missing_messages")
	loop.Tick(context.Background())
	if g.sessions() != "1" {
		t.Fatal("a tick over broken storage must not prune")
	}
	g.ddl("ALTER TABLE r2_missing_messages RENAME TO messages")
	loop.Tick(context.Background())
	if g.sessions() != "0" {
		t.Fatal("the next tick must retry and prune after storage is repaired")
	}
}
