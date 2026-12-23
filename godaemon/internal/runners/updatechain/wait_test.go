package updatechain

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeUpdates struct {
	mu    sync.Mutex
	ch    chan struct{}
	asked int
}

func (f *fakeUpdates) StartChained(context.Context, http.Header, string, *string, *string, cliupdate.Runner, *string) (map[string]any, error) {
	return nil, nil
}

func (f *fakeUpdates) Finished() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.ch == nil {
		f.ch = make(chan struct{})
	}
	return f.ch
}

func (f *fakeUpdates) fire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch != nil {
		close(f.ch)
		f.ch = nil
	}
}

func (f *fakeUpdates) snapshots() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

type noRunner struct{ cliupdate.Runner }
type noHosts struct{}
type noBulk struct{}
type noEvents struct{}

func (noHosts) Fence(context.Context, ports.HostID) (*ports.HostFence, error) { return nil, nil }
func (noBulk) Candidates(context.Context, *reconcile.Scope) ([]reconcile.Cand, error) {
	return nil, nil
}
func (noEvents) Emit(context.Context, string, any) error { return nil }

type waitRig struct {
	svc *Service
	up  *fakeUpdates
}

func newWaitRig(t *testing.T, recheck time.Duration, startedAt string) waitRig {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	up := &fakeUpdates{}
	svc, err := New(context.Background(), Deps{
		Store: store, Updates: up, Runner: noRunner{}, Hosts: noHosts{}, Bulk: noBulk{}, Events: noEvents{},
		ScheduleIDs: func(context.Context, []string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	svc.recheck = recheck
	r := waitRig{svc: svc, up: up}
	r.exec(t, "INSERT INTO cli_update_chains (id, status, members, started_at, updated_at) VALUES ('chain', 'running', '[]', ?, ?)", startedAt, startedAt)
	r.exec(t, "INSERT INTO cli_updates (id, host, kind, target_version, status, phase, boot, started_at, updated_at) VALUES ('u1', 'local', 'claude', '1.0.0', 'running', 'installing', 'b', ?, ?)", startedAt, startedAt)
	r.exec(t, "INSERT INTO cli_update_chain_members (update_id, chain_id) VALUES ('u1', 'chain')")
	return r
}

func (r waitRig) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if err := r.svc.exec(context.Background(), stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

type waited struct {
	snap     *snapshot
	timedOut bool
}

func (r waitRig) wait(limit time.Duration) <-chan waited {
	out := make(chan waited, 1)
	go func() {
		snap, timedOut := r.svc.waitInstalls(context.Background(), "chain", limit)
		out <- waited{snap, timedOut}
	}()
	return out
}

func result(t *testing.T, ch <-chan waited) waited {
	t.Helper()
	select {
	case w := <-ch:
		return w
	case <-time.After(10 * time.Second):
		t.Fatal("waitInstalls did not return")
		return waited{}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func TestTheChainWaitsOnTheFinishedSignalInsteadOfPolling(t *testing.T) {
	r := newWaitRig(t, time.Hour, db.Now())
	done := r.wait(time.Hour)
	eventually(t, "first snapshot taken", func() bool { return r.up.snapshots() == 1 })
	select {
	case w := <-done:
		t.Fatalf("returned while the install is still running: %+v", w)
	case <-time.After(150 * time.Millisecond):
	}
	if n := r.up.snapshots(); n != 1 {
		t.Fatalf("%d snapshots while nothing changed", n)
	}
	r.exec(t, "UPDATE cli_updates SET status = 'done' WHERE id = 'u1'")
	r.up.fire()
	w := result(t, done)
	if w.snap == nil || w.timedOut || len(w.snap.done()) != 1 {
		t.Fatalf("after the install finished: %+v", w)
	}
	snap, err := r.svc.snapshot(context.Background(), "chain")
	if err != nil || snap.status != "restarting" {
		t.Fatalf("chain status = %+v err=%v", snap, err)
	}
}

func TestAMissedSignalIsCaughtByTheSlowRecheck(t *testing.T) {
	r := newWaitRig(t, 10*time.Millisecond, db.Now())
	done := r.wait(time.Hour)
	eventually(t, "first snapshot taken", func() bool { return r.up.snapshots() >= 1 })
	r.exec(t, "UPDATE cli_updates SET status = 'failed', result = '{\"reason\":\"boom\"}' WHERE id = 'u1'")
	w := result(t, done)
	if w.snap == nil || w.timedOut || !w.snap.has(installFailed) {
		t.Fatalf("after a failure nobody signalled: %+v", w)
	}
}

func TestTheChainLimitEndsTheWaitWithoutASignal(t *testing.T) {
	r := newWaitRig(t, time.Hour, db.Now())
	w := result(t, r.wait(60*time.Millisecond))
	if w.snap == nil || !w.timedOut || !w.snap.has(installRunning) {
		t.Fatalf("past the chain limit: %+v", w)
	}
}

func TestClosingTheServiceEndsTheWait(t *testing.T) {
	r := newWaitRig(t, time.Hour, db.Now())
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan waited, 1)
	go func() {
		snap, timedOut := r.svc.waitInstalls(ctx, "chain", time.Hour)
		out <- waited{snap, timedOut}
	}()
	eventually(t, "first snapshot taken", func() bool { return r.up.snapshots() == 1 })
	cancel()
	if w := result(t, out); w.snap != nil || w.timedOut {
		t.Fatalf("after cancel: %+v", w)
	}
}
