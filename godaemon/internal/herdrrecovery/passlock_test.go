package herdrrecovery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

var _ PassLock = (*reconcile.Runner)(nil)

type stubReconcileDeps struct {
	reconcile.HostState
	reconcile.BotStarter
	reconcile.BootRecovery
	reconcile.StartupRecovery
	entered chan string
	release chan struct{}
}

func (s *stubReconcileDeps) ReconcileLocked(ctx context.Context, host string) ([]reconcile.Lost, error) {
	s.entered <- host
	select {
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return nil, nil
}

func (s *stubReconcileDeps) ReconcileWithoutSweep(ctx context.Context, host string) ([]reconcile.Lost, error) {
	return s.ReconcileLocked(ctx, host)
}

func (s *stubReconcileDeps) SpawnRevive(string, []reconcile.Lost) {}

func realRunner(t *testing.T, f *fixture) (*reconcile.Runner, *stubReconcileDeps) {
	t.Helper()
	stub := &stubReconcileDeps{entered: make(chan string, 4), release: make(chan struct{})}
	r, err := reconcile.NewRunner(reconcile.RunnerDeps{Store: f.store, Reconciler: stub, Reviver: stub, Hosts: stub, Starter: stub, Boot: stub, Startup: stub})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r, stub
}

type funcRestarter func(ctx context.Context, bot ports.BotID) (ports.RunID, error)

func (fn funcRestarter) RestartBotResumeNative(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
	return fn(ctx, bot)
}

func TestRecoveryHoldsTheReconcileHostPassSoAReconcileWaits(t *testing.T) {
	f := newFixture(t)
	f.bot("a")
	f.run("a")
	runner, stub := realRunner(t, f)
	close(stub.release)
	reconciled := make(chan error, 1)
	f.s.d.PassLock = runner
	f.s.d.Restarter = funcRestarter(func(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
		go func() { reconciled <- runner.ReconcileHost(context.Background(), LocalHost) }()
		select {
		case <-stub.entered:
			return "", errors.New("reconcile ran while recovery held the host pass")
		case <-time.After(200 * time.Millisecond):
		}
		return "new-" + bot, nil
	})
	var guard Guard
	report := f.recover(&guard)
	if report == nil || len(report.Resumed) != 1 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v", report)
	}
	select {
	case <-stub.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the queued reconcile runs once recovery releases the lock")
	}
	if err := <-reconciled; err != nil {
		t.Fatal(err)
	}
}

func TestARunningReconcileMakesRecoveryWait(t *testing.T) {
	f := newFixture(t)
	f.bot("a")
	f.run("a")
	runner, stub := realRunner(t, f)
	f.s.d.PassLock = runner
	reconciled := make(chan error, 1)
	go func() { reconciled <- runner.ReconcileHost(context.Background(), LocalHost) }()
	<-stub.entered
	done := make(chan *Report, 1)
	go func() {
		var guard Guard
		done <- f.recover(&guard)
	}()
	select {
	case r := <-done:
		t.Fatalf("recovery finished while reconcile held the lock: %+v", r)
	case <-time.After(200 * time.Millisecond):
	}
	if len(f.restart.bots) != 0 {
		t.Fatal("no restart while reconcile holds the lock")
	}
	close(stub.release)
	if err := <-reconciled; err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r == nil || len(r.Resumed) != 1 {
			t.Fatalf("report = %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("recovery runs after the reconcile")
	}
}

func TestARestarterThatReentersTheHostPassFailsInsteadOfDeadlocking(t *testing.T) {
	f := newFixture(t)
	f.bot("a")
	f.run("a")
	runner, stub := realRunner(t, f)
	close(stub.release)
	f.s.d.PassLock = runner
	f.s.d.Restarter = funcRestarter(func(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
		return "", runner.ReconcileHost(ctx, LocalHost)
	})
	done := make(chan *Report, 1)
	go func() {
		var guard Guard
		done <- f.recover(&guard)
	}()
	select {
	case r := <-done:
		if r == nil || len(r.Failed) != 1 || r.Failed[0].Error != reconcile.ErrHostPassReentry.Error() {
			t.Fatalf("report = %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("re-entering the host pass deadlocked")
	}
	if err := runner.ReconcileHost(context.Background(), LocalHost); err != nil {
		t.Fatalf("the lock is free afterwards: %v", err)
	}
}
