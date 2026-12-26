package queue

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type deployEnv struct {
	*env
	typing *delivery.TypingTracker
	lease  *store.Lease
}

func newDeployEnv(t *testing.T) *deployEnv {
	d := &deployEnv{env: newEnv(t)}
	d.exec("UPDATE turns SET created_at=?", db.IsoIn(-3600))
	d.boot("boot-old")
	return d
}

func (d *deployEnv) boot(id string) {
	d.t.Helper()
	d.restart(id)
	d.typing = delivery.NewTypingTracker(d.clock.Now)
	d.s.d.BeginTyping = d.typing.Begin
	d.f.window = func(int) (*ports.WindowHeld, bool) {
		held, unreadable := maint.WindowHeldNow(context.Background(), d.store)
		return held, unreadable != nil
	}
}

func (d *deployEnv) takeWindow() bool {
	d.t.Helper()
	ctx := context.Background()
	out, err := store.CreateApproval(ctx, d.store, store.ApprovalRequest{Requester: "ops", Purpose: "restart", Scope: "x"}, false)
	if err != nil {
		d.t.Fatal(err)
	}
	id := out.Approval.ID
	if _, err := store.DecideApprovalFrom(ctx, d.store, id, "pending", "approved", "AGM", nil, nil); err != nil {
		d.t.Fatal(err)
	}
	if err := d.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE supervisor_approvals SET decided_at=? WHERE id=?", db.IsoIn(-600), id)
		return err
	}); err != nil {
		d.t.Fatal(err)
	}
	window := maint.Deps{Store: d.store, Typing: d.typing}
	if _, err := window.Acquire(ctx, maint.AcquireRequest{Resource: "restart", Owner: "ops", ApprovalID: id, TTLSecs: 300, RequireIdle: true}); err != nil {
		return false
	}
	if d.lease, err = store.LeaseByResource(ctx, d.store, "restart"); err != nil {
		d.t.Fatal(err)
	}
	return true
}

func (d *deployEnv) swapped() {
	d.t.Helper()
	d.boot("boot-new")
	if ok, err := store.ReleaseLease(context.Background(), d.store, "restart", "ops", d.lease.Fence); err != nil || !ok {
		d.t.Fatal("release", ok, err)
	}
	d.clearBackoff()
	d.flush()
	d.flush()
}

func (d *deployEnv) sentOnce(at string) {
	d.t.Helper()
	d.expect("q", "in_flight/ok/r")
	if n := d.f.typedCount(); n != 1 {
		d.t.Fatalf("%s: typed %d times, want 1", at, n)
	}
}

func TestAnHourOldQueuedTurnBlocksTheDeployOnlyWhileItIsTyped(t *testing.T) {
	d := newDeployEnv(t)
	d.f.deliver = func(string, bool) (Delivered, error) {
		d.clock.Advance(2 * time.Second)
		if d.takeWindow() {
			t.Error("the window was given away 2 s after typing began")
		}
		return Delivered{Kind: Submitted}, nil
	}
	d.flush()
	d.f.deliver = nil
	if !d.takeWindow() {
		t.Fatal("nothing is being typed any more: the window must be free")
	}
	d.swapped()
	d.sentOnce("restart after the delivery was recorded")
}

func TestARestartWhileNobodyTypesTheQueuedTurnSendsItOnce(t *testing.T) {
	d := newDeployEnv(t)
	if !d.takeWindow() {
		t.Fatal("an hour-old queued turn nobody is typing must not block")
	}
	d.flush()
	if d.f.typedCount() != 0 {
		t.Fatal("typed under a held window")
	}
	d.swapped()
	d.sentOnce("restart before the claim")
}

func TestTheDeployWaitsFromTheWindowCheckUntilTheDeliveryIsRecorded(t *testing.T) {
	d := newDeployEnv(t)
	d.s.beforeClaim = func(ports.BotID) {
		if d.takeWindow() {
			t.Error("taken between the flush's window check and its claim")
		}
	}
	d.flush()
	d.sentOnce("no restart got in between")
}

func TestAWindowTakenAfterTheProtectionLapsedStopsTheFirstKey(t *testing.T) {
	d := newDeployEnv(t)
	d.f.deliver = func(string, bool) (Delivered, error) {
		d.clock.Advance(delivery.MaxTypingBlock)
		if !d.takeWindow() {
			t.Error("60 s without a key must stop blocking")
		}
		if !d.typing.Restart("b") {
			t.Error("the lapse must be reported before the first key")
		}
		return Delivered{Kind: NotAttempted, Reason: "maintenance_window", Retry: true}, nil
	}
	d.flush()
	d.expect("q", "queued/pending/-")
	d.f.deliver = nil
	d.swapped()
	d.sentOnce("restart after a preparation of over 60 s")
}
