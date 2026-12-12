package observed

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func fixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/" + path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func toolRunning(t *testing.T) string {
	return fixture(t, "answerable_fixtures/claude-false-blocked-tool-running.txt")
}

func bashPermission(t *testing.T) string {
	return fixture(t, "fixtures/claude-2.1.287-bash-permission.txt")
}

func blockedEnv(t *testing.T, screen string) *env {
	t.Helper()
	e := menuEnv(t)
	e.exec("UPDATE runs SET agent_status='blocked'")
	e.setScreen(screen)
	return e
}

func (e *env) settleFalse() bool {
	e.t.Helper()
	ok, err := e.tr.SettleFalseBlocked(context.Background(), e.run())
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func (e *env) reblock() bool {
	e.t.Helper()
	ok, err := e.tr.ReblockIfPrompt(context.Background(), e.run())
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func (e *env) settleTwice() bool {
	e.t.Helper()
	if e.settleFalse() {
		e.t.Fatal("the first read only counts and waits for the next to confirm")
	}
	eq(e.t, e.status(), "blocked", "after the first read")
	e.clock.Advance(1100 * time.Millisecond)
	return e.settleFalse()
}

func TestABlockedRunWhosePaneHasNothingToAnswerIsSettledAfterTwoReads(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	if !e.settleTwice() {
		t.Fatal("not settled")
	}
	eq(t, e.status(), "working", "status")
	if !e.tr.FalseBlockedOwned("r") {
		t.Fatal("no receipt")
	}
	eq(t, e.pushed, 1, "bot status pushed")
	eq(t, e.flushes, 0, "working does not flush the queue")
}

func TestTwoReadsInsideTheMinimumSpanDoNotSettle(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	e.settleFalse()
	e.clock.Advance(900 * time.Millisecond)
	if e.settleFalse() {
		t.Fatal("settled before the minimum span")
	}
	e.clock.Advance(200 * time.Millisecond)
	if !e.settleFalse() {
		t.Fatal("not settled once the span passed")
	}
}

func TestAnIdleComposerWithoutAnInFlightTurnSettlesToIdleAndFlushes(t *testing.T) {
	e := blockedEnv(t, menuIdle)
	e.completeMenuTurn("completed")
	if !e.settleTwice() {
		t.Fatal("not settled")
	}
	eq(t, e.status(), "idle", "status")
	eq(t, e.flushes, 1, "idle flushes the queue")
}

func TestAnIdleComposerWithAnInFlightTurnSettlesToUnknown(t *testing.T) {
	e := blockedEnv(t, menuIdle)
	if !e.settleTwice() {
		t.Fatal("not settled")
	}
	eq(t, e.status(), "unknown", "status")
}

func TestARealPromptKeepsTheRunBlocked(t *testing.T) {
	e := blockedEnv(t, bashPermission(t))
	if e.settleFalse() {
		t.Fatal("first read settled")
	}
	e.clock.Advance(1100 * time.Millisecond)
	if e.settleFalse() {
		t.Fatal("second read settled")
	}
	eq(t, e.status(), "blocked", "status")
	e.setScreen(readError)
	e.settleFalse()
	eq(t, e.status(), "blocked", "after a read error")
}

func TestAPromptThatShowsUpBetweenTheTwoReadsCancelsTheSettle(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	if e.settleFalse() {
		t.Fatal("first read settled")
	}
	e.setScreen(bashPermission(t))
	e.clock.Advance(1100 * time.Millisecond)
	if e.settleFalse() {
		t.Fatal("prompt read settled")
	}
	e.setScreen(toolRunning(t))
	if e.settleFalse() {
		t.Fatal("the count was not reset by the prompt")
	}
	eq(t, e.status(), "blocked", "status")
}

func TestAReadErrorResetsTheClearCount(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	e.settleFalse()
	e.setScreen(readError)
	e.clock.Advance(1100 * time.Millisecond)
	if e.settleFalse() {
		t.Fatal("an unreadable pane settled the run")
	}
	eq(t, e.status(), "blocked", "after the read error")
	e.setScreen(toolRunning(t))
	if e.settleFalse() {
		t.Fatal("a failed read did not reset the count")
	}
	eq(t, e.status(), "blocked", "after the first read past the error")
}

func TestAMenuReceiptOrABlockedReasonLeavesTheRunAlone(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	e.tr.put(menuKey("r"), owner{})
	e.settleFalse()
	e.clock.Advance(1100 * time.Millisecond)
	if e.settleFalse() {
		t.Fatal("settled a run whose menu we own")
	}
	e.tr.drop(menuKey("r"))
	e.mu.Lock()
	e.blockedReason = true
	e.mu.Unlock()
	e.settleFalse()
	e.clock.Advance(1100 * time.Millisecond)
	if e.settleFalse() {
		t.Fatal("settled a run with a known blocked reason")
	}
	eq(t, e.status(), "blocked", "status")
}

func TestANonClaudeOrNonBlockedRunIsNotSettled(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	e.exec("UPDATE bots SET kind='codex'")
	if e.settleTwice() {
		t.Fatal("codex settled")
	}
	e2 := blockedEnv(t, toolRunning(t))
	e2.exec("UPDATE runs SET agent_status='idle'")
	for range 2 {
		if e2.settleFalse() {
			t.Fatal("idle run settled")
		}
	}
}

func TestABusyBotLockDefersTheSettle(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	e.settleFalse()
	e.clock.Advance(1100 * time.Millisecond)
	guard, err := e.tr.d.Locks.LockBot(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if e.settleFalse() {
		t.Fatal("settled under a busy lock")
	}
	guard.Unlock()
	eq(t, e.status(), "blocked", "status")
}

func TestASettledRunGoesBackToBlockedWhenAPromptAppearsAndHerdrStayedSilent(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	if !e.settleTwice() {
		t.Fatal("not settled")
	}
	eq(t, e.status(), "working", "settled")
	if e.reblock() {
		t.Fatal("reblocked without a prompt")
	}
	eq(t, e.status(), "working", "no prompt")
	e.setScreen(bashPermission(t))
	if !e.reblock() {
		t.Fatal("not reblocked")
	}
	eq(t, e.status(), "blocked", "reblocked")
	if e.tr.FalseBlockedOwned("r") {
		t.Fatal("receipt kept")
	}
}

func TestAHerdrStatusAfterTheSettleWinsOverTheReceipt(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	if !e.settleTwice() {
		t.Fatal("not settled")
	}
	e.exec("UPDATE runs SET agent_status='idle', agent_status_since='2030-01-01T00:00:00.000Z'")
	e.setScreen(bashPermission(t))
	if e.reblock() {
		t.Fatal("reblocked over herdr")
	}
	eq(t, e.status(), "idle", "status")
	if e.tr.FalseBlockedOwned("r") {
		t.Fatal("receipt kept")
	}
}

func TestAReblockAcrossASessionChangeIsRefused(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	if !e.settleTwice() {
		t.Fatal("not settled")
	}
	e.exec("UPDATE runs SET native_session_id='moved'")
	e.setScreen(bashPermission(t))
	if e.reblock() {
		t.Fatal("reblocked a new session")
	}
	eq(t, e.status(), "working", "status")
	if e.tr.FalseBlockedOwned("r") {
		t.Fatal("receipt kept")
	}
}

func TestANewBlockedEdgeRestartsTheClearCount(t *testing.T) {
	e := blockedEnv(t, toolRunning(t))
	e.settleFalse()
	e.exec("UPDATE runs SET agent_status_since='2031-01-01T00:00:00.000Z'")
	e.clock.Advance(1100 * time.Millisecond)
	if e.settleFalse() {
		t.Fatal("a read from the previous blocked edge counted toward the new one")
	}
	e.clock.Advance(1100 * time.Millisecond)
	if !e.settleFalse() {
		t.Fatal("not settled on the new edge")
	}
}

func TestAHostMoveDuringTheMenuReleaseResetsTheClearCount(t *testing.T) {
	e := menuEnv(t)
	e.blockOnAClosedTurn()
	e.setScreen(menuIdle)
	e.observeMenu()
	e.exec("UPDATE projects SET host='elsewhere'")
	e.observeMenu()
	e.exec("UPDATE projects SET host='local'")
	e.observeMenu()
	eq(t, e.status(), "blocked", "a read on the wrong host counted toward the release")
	e.observeMenu()
	eq(t, e.status(), "unknown", "released")
}

type hostChangeBeforeFalseSettle struct {
	fakeHost
	query string
}

func (h hostChangeBeforeFalseSettle) RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
	h.e.exec(h.query)
	return h.fakeHost.RunIfCurrent(ctx, fence, fn)
}

func TestFalseBlockedDiscardsTheFrameWhenTheRunChanges(t *testing.T) {
	for _, tc := range []struct{ name, update, status string }{
		{"newer herdr status", "UPDATE runs SET agent_status='idle', agent_status_since='2020-01-01T00:00:02.000Z'", "idle"},
		{"replacement pane", "UPDATE runs SET pane_id='new-pane', native_session_id='new-session'", "blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := blockedEnv(t, toolRunning(t))
			e.tr.d.Host = hostChangeBeforeFalseSettle{fakeHost{e}, tc.update}
			if e.settleTwice() || e.status() != tc.status || e.pushed != 0 || e.flushes != 0 {
				t.Fatalf("stale frame: status=%s pushes=%d flushes=%d", e.status(), e.pushed, e.flushes)
			}
		})
	}
}
