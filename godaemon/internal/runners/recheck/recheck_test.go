package recheck

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	observe "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/recheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type blockingHost struct {
	Host
	block   chan struct{}
	started atomic.Int64
}

func (h *blockingHost) ReconcileHost(ctx context.Context, _ string) error {
	h.started.Add(1)
	select {
	case <-h.block:
	case <-ctx.Done():
	}
	return nil
}

type noopObserver struct{}

func (noopObserver) Observe(context.Context, observe.Bot, db.Run) (observe.Observed, error) {
	return observe.Observed{}, nil
}

type noopWarnings struct{}

func (noopWarnings) Clear(string) bool { return false }

type noopDurations struct{}

func (noopDurations) Duration(string) (lcaux.BackgroundDuration, bool) {
	return lcaux.BackgroundDuration{}, false
}

func TestUsualFlowsBoundsConcurrentReconcileTasks(t *testing.T) {
	store, _ := testdb.ShadowStore(t, "")
	tasks := &portstest.FakeBgTasks{}
	host := &blockingHost{block: make(chan struct{})}
	r, err := New(Deps{
		Store:    store,
		Locks:    portstest.NewFakeBotLock(),
		Tasks:    tasks,
		Lifetime: context.Background(),
		Host:     host,
		Observer: noopObserver{},
		Warnings: noopWarnings{},
		Jobs:     noopDurations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	const burst = MaxReconcileTasks + 16
	for range burst {
		r.usualFlows(canceled, "h1", db.Run{ID: "r1", BotID: "b1"}, nil)
	}
	deadline := time.Now().Add(2 * time.Second)
	for host.started.Load() < MaxReconcileTasks && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	got := host.started.Load()
	close(host.block)
	tasks.Wait()
	if got > MaxReconcileTasks {
		t.Fatalf("spawned %d concurrent reconcile tasks; want at most %d", got, MaxReconcileTasks)
	}
	r.usualFlows(context.Background(), "h1", db.Run{ID: "r1", BotID: "b1"}, nil)
	tasks.Wait()
	if host.started.Load() != got+1 {
		t.Fatalf("slot not released after reconcile finished: started=%d want=%d", host.started.Load(), got+1)
	}
}
