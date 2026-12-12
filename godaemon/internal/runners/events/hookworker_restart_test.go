package events

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestAnAcceptedHookSurvivesARestartBeforeItIsProcessed(t *testing.T) {
	e := newHookEnv(t)
	e.accept(stopBody("hooky", "p1"))
	pending, err := e.inbox.Pending(context.Background(), testNow, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending before restart = %d, %v", len(pending), err)
	}
	ids := e.ids("hooky")

	locks := appstate.NewBotLocks()
	inbox := hookinbox.Inbox{DB: e.inbox.DB, Clock: portstest.NewFakeClock(1_790_000_000_000)}
	proc := &fakeProc{
		locks:        locks,
		claimStarted: newArrivals(t),
		started:      newArrivals(t),
		claimGate:    make(chan struct{}),
		stopGates:    map[string]chan struct{}{},
		failOnce:     map[string]bool{},
	}
	t.Cleanup(proc.openClaims)
	restarted := NewWorker(inbox, proc)
	restarted.now = func() string { return testNow }
	done := newArrivals(t)
	restarted.onDone = func(id string) { done.ch <- id }

	n, err := restarted.DrainOnce(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("drain after restart = %d, %v; want 1", n, err)
	}
	proc.started.await(ids[0])
	done.await(ids[0])
	if !e.processed(ids[0]) {
		t.Fatal("the replayed hook must be marked processed")
	}
	pending, err = inbox.Pending(context.Background(), testNow, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after restart = %d, %v; want empty", len(pending), err)
	}
}
