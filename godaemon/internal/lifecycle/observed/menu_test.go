package observed

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

const (
	readError  = "__READ_ERROR__"
	menuScreen = "Choose an option\n❯ 1. First\n  2. Second\n"
	menuIdle   = "❯ Work\n⏺ Done\n✻ Cooked for 2s\n──────\n❯\n──────\n"
	permission = "────────────────────────────────\n Bash command\n echo fixture\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n Esc to cancel\n"
)

func menuEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status='idle'")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('tm','c','r','web','in_flight','ok',?)", db.Now())
	e.setScreen(busyScreen)
	return e
}

func permissionEnv(t *testing.T) *env {
	t.Helper()
	e := menuEnv(t)
	e.exec("UPDATE runs SET native_session_id='native-1', agent_status='working'")
	e.setScreen(permission)
	return e
}

func (e *env) setScreen(s string) {
	e.mu.Lock()
	e.screen = s
	e.mu.Unlock()
}

func (e *env) observeMenu() {
	e.t.Helper()
	e.observeMenuWith(context.Background())
}

func (e *env) observeMenuWith(ctx context.Context) {
	e.t.Helper()
	if _, err := e.tr.ObserveMenu(ctx, e.run()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) notify(ctx context.Context, at time.Time) error {
	return e.tr.ObservePermissionNotification(ctx, e.run(), at)
}

func (e *env) completeMenuTurn(status string) {
	e.exec("UPDATE turns SET status=?, completed_at=? WHERE id='tm'", status, db.Now())
}

func (e *env) newerTurn(id string) {
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,'c','r','web','in_flight','ok',?)", id, db.IsoIn(1))
}

func (e *env) since() *string { return e.run().AgentStatusSince }

func TestAPermissionNotificationWakesAFreshScreenAndAReplayIsIdempotent(t *testing.T) {
	e := permissionEnv(t)
	if err := e.notify(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "blocked", "status")
	since := e.since()
	if err := e.notify(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !eqp(e.since(), since) {
		t.Fatal("replay moved agent_status_since")
	}
	var live *db.Turn
	_ = e.store.Read(func(q db.CoreConn) (err error) {
		live, err = db.InFlightTurn(context.Background(), q, "r")
		return err
	})
	if live == nil || live.ID != "tm" {
		t.Fatal("the in-flight turn changed")
	}
}

func TestAPermissionNotificationRetriesWhenTheBotLockIsBusy(t *testing.T) {
	e := permissionEnv(t)
	guard, err := e.tr.d.Locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.notify(context.Background(), time.Now()); !errors.Is(err, ErrPermissionObservationBusy) {
		t.Fatalf("busy lock: %v", err)
	}
	eq(t, e.status(), "working", "status under a busy lock")
	guard.Unlock()
	if err := e.notify(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "blocked", "status after retry")
}

func TestAPermissionNotificationRejectsOldOrUnrelatedInput(t *testing.T) {
	e := permissionEnv(t)
	if err := e.notify(context.Background(), time.Now().Add(-300*time.Second)); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "old notification")
	e.setScreen(menuIdle)
	if err := e.notify(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "idle screen")
	e.setScreen(menuScreen)
	if err := e.notify(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "a non-permission menu")
}

func TestALatePermissionNotificationCannotReopenATerminalTurn(t *testing.T) {
	e := permissionEnv(t)
	e.completeMenuTurn("completed")
	if err := e.notify(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "status")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt taken")
	}
}

func TestAPermissionNotificationCannotReopenATurnCompletedDuringTheRead(t *testing.T) {
	e := permissionEnv(t)
	ctx, hooks := racepoint.With(context.Background())
	hooks.Arm(PointMenuBeforeCAS, "r", func(context.Context) { e.completeMenuTurn("completed") })
	if err := e.notify(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, hooks.Hits(PointMenuBeforeCAS, "r"), 1, "race point hit")
	eq(t, e.status(), "working", "status")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt taken")
	}
}

func TestAPermissionNotificationCannotCrossASessionOrRunChangeDuringTheRead(t *testing.T) {
	for _, change := range []string{"UPDATE runs SET native_session_id='new-session'", "UPDATE runs SET state='stopped'"} {
		e := permissionEnv(t)
		ctx, hooks := racepoint.With(context.Background())
		hooks.Arm(PointMenuBeforeCAS, "r", func(context.Context) { e.exec(change) })
		if err := e.notify(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		eq(t, hooks.Hits(PointMenuBeforeCAS, "r"), 1, change)
		eq(t, e.status(), "working", change)
		if e.tr.MenuOwned("r") {
			t.Fatal("receipt taken: " + change)
		}
	}
}

func TestASyntheticInFlightMenuIsBlocked(t *testing.T) {
	e := menuEnv(t)
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(t, e.status(), "blocked", "in-flight menu should be visible")
	eq(t, e.pushed, 1, "bot status pushed")
}

func TestAnInFlightMenuBlocksOnlyADeliveredTurnAndClearsAfterTwoReads(t *testing.T) {
	e := menuEnv(t)
	e.setScreen(menuScreen)
	e.exec("UPDATE turns SET delivery='pending' WHERE id='tm'")
	e.observeMenu()
	eq(t, e.status(), "idle", "undelivered")
	e.exec("UPDATE turns SET delivery='ok' WHERE id='tm'")
	e.observeMenu()
	eq(t, e.status(), "blocked", "delivered")
	e.setScreen(menuIdle)
	e.observeMenu()
	eq(t, e.status(), "blocked", "first clear read")
	e.setScreen(readError)
	e.observeMenu()
	e.setScreen(menuIdle)
	e.observeMenu()
	eq(t, e.status(), "blocked", "a failed read resets the count")
	e.observeMenu()
	eq(t, e.status(), "unknown", "second consecutive clear read")
	eq(t, e.flushes, 0, "no queue flush")
}

func TestAnInFlightMenuReceiptCannotRestoreANewTurn(t *testing.T) {
	e := menuEnv(t)
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(t, e.status(), "blocked", "blocked")
	e.completeMenuTurn("completed")
	e.setScreen(menuIdle)
	e.newerTurn("tn")
	e.observeMenu()
	e.observeMenu()
	eq(t, e.status(), "blocked", "status")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt kept")
	}
}

func TestADelayedInFlightMenuReadCannotBlockANewTurn(t *testing.T) {
	e := menuEnv(t)
	e.setScreen(menuScreen)
	ctx, hooks := racepoint.With(context.Background())
	hooks.Arm(PointMenuBeforeCAS, "r", func(context.Context) {
		e.completeMenuTurn("completed")
		e.newerTurn("tn")
	})
	e.observeMenuWith(ctx)
	eq(t, hooks.Hits(PointMenuBeforeCAS, "r"), 1, "race point hit")
	eq(t, e.status(), "idle", "status")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt taken")
	}
}

func TestAnInFlightMenuAllowsNormalTurnCompletion(t *testing.T) {
	e := menuEnv(t)
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(t, e.status(), "blocked", "blocked")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('tq','c',NULL,'web','queued','pending',?)", db.IsoIn(1))
	e.completeMenuTurn("completed")
	e.setScreen(menuIdle)
	e.observeMenu()
	e.observeMenu()
	eq(t, e.status(), "unknown", "the queued turn must not invalidate the menu owner")
}

func TestACompletedFallbackWithALiveMenuIsBlockedWithoutAnInFlightTurn(t *testing.T) {
	e := menuEnv(t)
	e.completeMenuTurn("completed_fallback")
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(t, e.status(), "blocked", "a live menu must be visible after the turn is closed")
}

func TestAnOldCompletedTurnDoesNotMakeAMenuBlocking(t *testing.T) {
	e := menuEnv(t)
	e.exec("UPDATE turns SET status='completed', completed_at=? WHERE id='tm'", db.IsoIn(-1900))
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(t, e.status(), "idle", "a menu after a turn closed half an hour ago is not ours")
}

func TestAMenuRequiresTwoFreshClearReadsAndReleasesToUnknown(t *testing.T) {
	e := menuEnv(t)
	e.completeMenuTurn("completed_fallback")
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(t, e.status(), "blocked", "blocked")
	e.setScreen(menuIdle)
	e.observeMenu()
	eq(t, e.status(), "blocked", "first clear read")
	e.setScreen(readError)
	e.observeMenu()
	eq(t, e.status(), "blocked", "read error")
	e.setScreen(menuIdle)
	e.observeMenu()
	eq(t, e.status(), "blocked", "failed reads reset the consecutive count")
	e.observeMenu()
	eq(t, e.status(), "unknown", "released")
	eq(t, e.flushes, 0, "no queue flush")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt kept after release")
	}
}

func TestALateWorkingFinishDoesNotRemoveTheMenuReceipt(t *testing.T) {
	e := menuEnv(t)
	e.exec("UPDATE runs SET agent_status='idle'")
	st, err := e.tr.capture(context.Background(), e.run())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.tr.Observe(context.Background(), fakeClient{e}, st, "tm", "claude", busyScreen); err != nil {
		t.Fatal(err)
	}
	e.completeMenuTurn("completed_fallback")
	e.exec("UPDATE runs SET agent_status='idle'")
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(t, e.status(), "blocked", "blocked")
	if _, err := e.tr.Finish(context.Background(), "r", "tm"); err != nil {
		t.Fatal(err)
	}
	if !e.tr.MenuOwned("r") {
		t.Fatal("finish removed the menu receipt")
	}
	eq(t, e.status(), "blocked", "status")
}

func TestAMenuFollowedByWorkingAlsoReleasesOnlyAfterTwoReads(t *testing.T) {
	e := menuEnv(t)
	e.completeMenuTurn("completed_fallback")
	e.setScreen(menuScreen)
	e.observeMenu()
	e.setScreen(busyScreen)
	e.observeMenu()
	eq(t, e.status(), "blocked", "first busy read")
	e.observeMenu()
	eq(t, e.status(), "unknown", "second busy read")
	eq(t, e.flushes, 0, "no queue flush")
}

func TestANewTurnFencesTheOldMenuReceipt(t *testing.T) {
	e := menuEnv(t)
	e.completeMenuTurn("completed_fallback")
	e.setScreen(menuScreen)
	e.observeMenu()
	e.newerTurn("tn")
	e.setScreen(menuIdle)
	e.observeMenu()
	e.observeMenu()
	eq(t, e.status(), "blocked", "status")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt kept")
	}
}

func TestAnotherMenuOwnerOnScreenDropsTheReceiptWithoutReleasing(t *testing.T) {
	e := menuEnv(t)
	e.completeMenuTurn("completed_fallback")
	e.setScreen(menuScreen)
	e.observeMenu()
	b, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/fixtures/claude-2.1.281-dangerous-rm.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !otherMenuOwner(string(b)) {
		t.Fatal("the dangerous rm prompt is owned by another handler")
	}
	e.setScreen(string(b))
	e.observeMenu()
	eq(t, e.status(), "blocked", "status")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt kept under another owner")
	}
}

func TestABlockedRunWithoutOurReceiptIsLeftAlone(t *testing.T) {
	e := menuEnv(t)
	e.exec("UPDATE runs SET agent_status='blocked'")
	e.setScreen(menuIdle)
	e.observeMenu()
	e.observeMenu()
	eq(t, e.status(), "blocked", "herdr's own blocked")
}

func TestANonClaudeBotNeverGetsAMenuBlock(t *testing.T) {
	e := menuEnv(t)
	e.exec("UPDATE bots SET kind='codex'")
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(t, e.status(), "idle", "codex")
}

func TestAPermissionNotificationFromAnOlderHostGenerationIsIgnored(t *testing.T) {
	e := permissionEnv(t)
	e.exec("UPDATE runs SET host_generation=5")
	if err := e.notify(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	eq(t, e.status(), "working", "a stale host generation blocked the run")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt taken")
	}
}

func (e *env) blockOnAClosedTurn() {
	e.t.Helper()
	e.completeMenuTurn("completed_fallback")
	e.setScreen(menuScreen)
	e.observeMenu()
	eq(e.t, e.status(), "blocked", "blocked")
}

func TestAnUnreadableFrameBetweenTwoClearReadsResetsTheCount(t *testing.T) {
	e := menuEnv(t)
	e.blockOnAClosedTurn()
	e.setScreen(menuIdle)
	e.observeMenu()
	e.setScreen("loading...")
	e.observeMenu()
	e.setScreen(menuIdle)
	e.observeMenu()
	eq(t, e.status(), "blocked", "a frame that is neither a menu nor clear resets the count")
	e.observeMenu()
	eq(t, e.status(), "unknown", "released")
}

func TestTheMenuComingBackResetsTheClearCount(t *testing.T) {
	e := menuEnv(t)
	e.blockOnAClosedTurn()
	e.setScreen(menuIdle)
	e.observeMenu()
	e.setScreen(menuScreen)
	e.observeMenu()
	e.setScreen(menuIdle)
	e.observeMenu()
	eq(t, e.status(), "blocked", "the menu reappearing resets the count")
	e.observeMenu()
	eq(t, e.status(), "unknown", "released")
}

func TestAHerdrStatusAfterTheMenuBlockDropsTheReceipt(t *testing.T) {
	e := menuEnv(t)
	e.blockOnAClosedTurn()
	e.exec("UPDATE runs SET agent_status='idle', agent_status_since='2031-01-01T00:00:00.000Z'")
	e.setScreen(menuIdle)
	e.observeMenu()
	if e.tr.MenuOwned("r") {
		t.Fatal("a receipt survived herdr's own status change")
	}
	eq(t, e.status(), "idle", "status")
}

func (e *env) observeMenuRacing(f func()) *racepoint.Hooks {
	e.t.Helper()
	ctx, hooks := racepoint.With(context.Background())
	hooks.Arm(PointMenuBeforeCAS, "r", func(context.Context) { f() })
	e.observeMenuWith(ctx)
	return hooks
}

func TestANewerClosedTurnDuringTheReadFencesTheMenuBlock(t *testing.T) {
	e := menuEnv(t)
	e.completeMenuTurn("completed_fallback")
	e.setScreen(menuScreen)
	e.observeMenuRacing(func() {
		e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('tn','c','r','web','completed','ok',?,?)", db.IsoIn(1), db.Now())
	})
	eq(t, e.status(), "idle", "a menu from an older turn blocked the run")
	if e.tr.MenuOwned("r") {
		t.Fatal("receipt taken")
	}
}

func TestATurnThatAgesOutDuringTheReadIsNotBlocked(t *testing.T) {
	e := menuEnv(t)
	e.completeMenuTurn("completed")
	e.setScreen(menuScreen)
	e.observeMenuRacing(func() {
		e.exec("UPDATE turns SET completed_at=? WHERE id='tm'", db.IsoIn(-1900))
	})
	eq(t, e.status(), "idle", "a turn closed over half an hour ago blocked the run")
}

func TestAnUndeliveredTurnIsNotBlockedEvenIfDeliveryLandsDuringTheRead(t *testing.T) {
	e := menuEnv(t)
	e.exec("UPDATE turns SET delivery='pending' WHERE id='tm'")
	e.setScreen(menuScreen)
	e.observeMenuRacing(func() { e.exec("UPDATE turns SET delivery='ok' WHERE id='tm'") })
	eq(t, e.status(), "idle", "an undelivered turn was judged by a later write")
}

func TestAnOlderInFlightTurnKeepsAClosedTurnsMenuFromBlocking(t *testing.T) {
	e := menuEnv(t)
	e.exec("UPDATE turns SET created_at='2021-01-01T00:00:00.000Z' WHERE id='tm'")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('tc','c','r','web','completed_fallback','ok',?,?)", db.Now(), db.Now())
	e.setScreen(menuScreen)
	e.observeMenuRacing(func() { e.completeMenuTurn("completed") })
	eq(t, e.status(), "idle", "a closed turn's menu blocked while another turn was live")
}
