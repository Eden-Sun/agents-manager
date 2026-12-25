package queue

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestFlushNeedsTheBotLock(t *testing.T) {
	e := newEnv(t)
	if err := e.s.FlushQueuedLocked(context.Background(), nil); !errors.Is(err, ErrBotLockNotHeld) {
		t.Fatal(err)
	}
	guard, _ := e.locks.LockBot(context.Background(), "b")
	guard.Unlock()
	if err := e.s.FlushQueuedLocked(context.Background(), guard); !errors.Is(err, ErrBotLockNotHeld) {
		t.Fatal(err)
	}
	e.expect("q", "queued/pending/-")
}

func TestScheduledWakeUpsSerializeOnTheBotLockAndSendOnce(t *testing.T) {
	e := newEnv(t)
	guard, _ := e.locks.LockBot(context.Background(), "b")
	for range 20 {
		e.s.ScheduleFlushQueued("b")
	}
	time.Sleep(20 * time.Millisecond)
	if e.f.typedCount() != 0 {
		t.Fatal("flush ran without the bot lock")
	}
	guard.Unlock()
	eventually(t, "flush", func() bool { return e.f.typedCount() > 0 })
	e.tasks.Wait()
	if e.f.typedCount() != 1 {
		t.Fatal("typed", e.f.typedCount())
	}
}

func TestWakeUpAfterShutdownDoesNothing(t *testing.T) {
	e := newEnv(t)
	e.tasks.Stop()
	e.s.ScheduleFlushQueued("b")
	e.s.ScheduleFlushRetry("b", time.Millisecond)
	e.tasks.Wait()
	e.expect("q", "queued/pending/-")
}

func TestTheRetryBackoffDoublesAndIsCapped(t *testing.T) {
	var secs []int
	for n := range int64(8) {
		secs = append(secs, int(RetryDelay(n)/time.Second))
	}
	if !slices.Equal(secs, []int{15, 30, 60, 120, 240, 300, 300, 300}) {
		t.Fatal(secs)
	}
	if RetryDelay(-3) != 15*time.Second || RetryDelay(1<<62) != 300*time.Second {
		t.Fatal("clamp")
	}
}

func TestOnlyOneRetryTimerPerBotAndItFiresOnce(t *testing.T) {
	e := newEnv(t)
	var fired atomic.Int32
	hit := func() { fired.Add(1) }
	if !e.s.ArmRetry("x", 15*time.Second, hit) || e.s.ArmRetry("x", 15*time.Second, hit) || e.s.ArmRetry("x", 600*time.Second, hit) || !e.s.ArmRetry("y", 15*time.Second, hit) {
		t.Fatal("arming rules")
	}
	e.clock.Advance(14 * time.Second)
	if fired.Load() != 0 {
		t.Fatal("early")
	}
	e.clock.Advance(2 * time.Second)
	eventually(t, "two timers", func() bool { return fired.Load() == 2 })
	e.clock.Advance(600 * time.Second)
	e.tasks.Wait()
	if fired.Load() != 2 || !e.s.ArmRetry("x", 30*time.Second, hit) {
		t.Fatal("fired", fired.Load())
	}
}

func TestASoonerRetryReplacesTheTimerAlreadyArmed(t *testing.T) {
	e := newEnv(t)
	var fired atomic.Int32
	mark := func(n int32) func() { return func() { fired.Add(n) } }
	if !e.s.ArmRetry("b", 60*time.Second, mark(60)) || !e.s.ArmRetry("b", 15*time.Second, mark(15)) {
		t.Fatal("arm")
	}
	if e.expectTimer() != 15*time.Second {
		t.Fatal("not replaced")
	}
	e.clock.Advance(16 * time.Second)
	eventually(t, "new timer", func() bool { return fired.Load() == 15 })
	if _, armed := e.timerLeft(); armed {
		t.Fatal("still armed")
	}
	e.clock.Advance(120 * time.Second)
	e.tasks.Wait()
	if fired.Load() != 15 || !e.s.ArmRetry("b", 30*time.Second, mark(30)) {
		t.Fatal("old timer fired", fired.Load())
	}
}

func TestAReplacedRetryTimerStopsInsteadOfWaitingOutItsDelay(t *testing.T) {
	e := newEnv(t)
	before := e.clock.Waiters()
	if !e.s.ArmRetry("b", 600*time.Second, func() {}) {
		t.Fatal("arm")
	}
	e.clock.BlockUntilWaiters(before + 1)
	if !e.s.ArmRetry("b", 15*time.Second, func() {}) {
		t.Fatal("rearm")
	}
	eventually(t, "replaced timer stopped", func() bool {
		return e.clock.Waiters() == before+1 && countTasks(e.tasks.Unfinished(), "queue-retry") == 1
	})
}

func countTasks(names []string, name string) int {
	n := 0
	for _, got := range names {
		if got == name {
			n++
		}
	}
	return n
}

func TestACancelledScheduleIsRetractedBeforeFlushAndFreesTheUserQueue(t *testing.T) {
	for _, change := range []string{"enabled=0", "deleted_at='2026-10-13T00:00:00.000Z'", "generation=2"} {
		e := newEnv(t)
		linkSchedule(e)
		e.exec("UPDATE schedules SET " + change)
		e.flush()
		e.expect("q", "failed/failed/-")
		if e.scalar("SELECT status FROM schedule_occurrences") != "cancelled" || e.f.typedCount() != 0 {
			t.Fatal(change)
		}
	}
}

func linkSchedule(e *env) {
	e.exec("INSERT INTO schedules (id,project_id,bot_id,name,prompt,mode,tz,spec_json,created_at,updated_at) VALUES ('s','p','b','schedule','ping','once','UTC','{}','t','t')")
	e.exec("INSERT INTO schedule_occurrences (id,schedule_id,source,scheduled_for,generation,bot_id,prompt,status,turn_id,conversation_id,created_at,updated_at) VALUES ('o','s','scheduled','t',1,'b','ping','queued','q','c','t','t')")
}

func TestAScheduleClaimChecksCancellationAtomically(t *testing.T) {
	e := newEnv(t)
	linkSchedule(e)
	e.exec("UPDATE schedules SET enabled=0")
	out, err := turnctl.ClaimQueued(context.Background(), e.raw, "q", "r")
	if err != nil || out.Kind != turnctl.Fenced {
		t.Fatal(out, err)
	}
	e.exec("UPDATE schedules SET enabled=1")
	out, err = turnctl.ClaimQueued(context.Background(), e.raw, "q", "r")
	if err != nil || out.Kind != turnctl.Applied {
		t.Fatal(out, err)
	}
}

func TestUnreadableScheduleStateDoesNotDeliverOrDiscard(t *testing.T) {
	e := newEnv(t)
	linkSchedule(e)
	e.exec("ALTER TABLE schedule_occurrences RENAME TO unavailable_occurrences")
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expect("q", "queued/pending/-")
	if e.f.typedCount() != 0 {
		t.Fatal("typed")
	}
}

func TestAnAgyRunWithBackgroundWorkKeepsThePromptQueued(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='agy'")
	e.exec("UPDATE turns SET awaits_idle=1")
	e.f.agyBusy = true
	e.flush()
	e.expect("q", "queued/pending/-")
	if e.expectTimer() != 15*time.Second || e.f.typedCount() != 0 {
		t.Fatal("agy busy")
	}
}

func TestQueueGuardsKeepAPIBotsOutAndRearmCLIBots(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='claude-api'")
	pending, err := e.s.PendingRetries(context.Background())
	if err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	e.flush()
	e.expect("q", "queued/pending/-")
	e.exec("ALTER TABLE bots RENAME TO hidden_bots")
	if _, err := e.s.PendingRetries(context.Background()); err == nil {
		t.Fatal("want error")
	}
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expect("q", "queued/pending/-")
}

func TestAMissingBotFlushPreservesQueueAndRetryCandidate(t *testing.T) {
	e := newEnv(t)
	e.exec("DELETE FROM bots")
	pending, err := e.s.PendingRetries(context.Background())
	if err != nil || len(pending) != 1 || pending[0].Bot != "b" {
		t.Fatal(pending, err)
	}
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expect("q", "queued/pending/-")
}

func TestAQueuedDispatchWaitsOutTheInterruptGraceButTheUsersOwnDoesNot(t *testing.T) {
	e := newEnv(t)
	e.f.grace = 40 * time.Second
	e.flush()
	e.expect("q", "queued/pending/-")
	if e.expectTimer() != 40*time.Second || e.turn("q").FlushRetries != 0 {
		t.Fatal("grace")
	}
	e.exec("UPDATE turns SET awaits_start=1, queue_class='relay'")
	e.flush()
	e.expect("q", "queued/pending/-")
	e.exec("UPDATE turns SET queue_class='user'")
	e.flush()
	e.expect("q", "in_flight/ok/r")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestAQueuedPromptWaitsOutAMaintenanceWindow(t *testing.T) {
	e := newEnv(t)
	e.f.held = &ports.WindowHeld{ExpiresAt: e.clock.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)}
	e.flush()
	e.expect("q", "queued/pending/-")
	if left := e.expectTimer(); left != maintRetryCap {
		t.Fatal(left)
	}
	e.forgetTimer()
	e.f.held = &ports.WindowHeld{ExpiresAt: isoAt(e.clock.Now().Add(5 * time.Second))}
	e.flush()
	if left := e.expectTimer(); left != 5*time.Second {
		t.Fatal(left)
	}
	e.f.held = nil
	e.flush()
	e.expect("q", "in_flight/ok/r")
}

func TestAMaintenanceWindowReleasedEarlyFlushesWithinTheRetryCapAndSendsOnce(t *testing.T) {
	e := newEnv(t)
	e.f.setHeld(&ports.WindowHeld{
		Resource:  "restart",
		Owner:     "ops",
		Fence:     1,
		ExpiresAt: e.clock.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339),
	})
	e.flush()
	e.expect("q", "queued/pending/-")
	if left := e.expectTimer(); left > maintRetryCap {
		t.Fatalf("retry timer %v exceeded cap %v", left, maintRetryCap)
	}
	e.clock.Advance(2 * time.Second)
	e.f.setHeld(nil)
	e.clock.Advance(maintRetryCap - 2*time.Second)
	eventually(t, "early window release flush", func() bool { return e.state("q") == "in_flight/ok/r" })
	e.tasks.Wait()
	e.clock.Advance(16 * time.Minute)
	e.tasks.Wait()
	if e.f.typedCount() != 1 {
		t.Fatalf("typed %d times, want 1", e.f.typedCount())
	}
}

func TestAnOpenMaintenanceWindowHoldsThePromptWithoutSpammingLogs(t *testing.T) {
	var logs syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	e := newEnv(t)
	e.f.setHeld(&ports.WindowHeld{
		Resource:  "restart",
		Owner:     "ops",
		Fence:     1,
		ExpiresAt: e.clock.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339),
	})
	e.flush()
	e.expect("q", "queued/pending/-")
	if count := strings.Count(logs.String(), "維護窗口開著"); count != 1 {
		t.Fatalf("initial log count = %d, want 1\n%s", count, logs.String())
	}
	for range 20 {
		before := e.f.windowCalls()
		e.clock.BlockUntilWaiters(1)
		e.clock.Advance(maintRetryCap)
		eventually(t, "maintenance recheck", func() bool {
			return e.f.windowCalls() > before && e.clock.Waiters() >= 1
		})
	}
	e.expect("q", "queued/pending/-")
	if e.f.typedCount() != 0 {
		t.Fatalf("typed %d times while window stayed open", e.f.typedCount())
	}
	if calls := e.f.windowCalls(); calls < 21 {
		t.Fatalf("window checked %d times, want >= 21", calls)
	}
	if count := strings.Count(logs.String(), "維護窗口開著"); count != 1 {
		t.Fatalf("repeated maintenance log count = %d, want 1\n%s", count, logs.String())
	}
	e.f.setHeld(nil)
	e.clock.Advance(maintRetryCap)
	eventually(t, "flush after window clears", func() bool { return e.state("q") == "in_flight/ok/r" })
	e.tasks.Wait()
	if e.f.typedCount() != 1 {
		t.Fatalf("typed %d times, want 1", e.f.typedCount())
	}

	e.exec("UPDATE turns SET status='completed' WHERE id='q'")
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES ('q2','c','web','queued','pending','pong','2026-01-01T00:01:00.000Z')")
	e.f.setHeld(&ports.WindowHeld{
		Resource:  "restart",
		Owner:     "ops",
		Fence:     2,
		ExpiresAt: e.clock.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339),
	})
	e.flush()
	e.expect("q2", "queued/pending/-")
	if count := strings.Count(logs.String(), "維護窗口開著"); count != 2 {
		t.Fatalf("new window log count = %d, want 2\n%s", count, logs.String())
	}
}

func TestAQueuedPromptStaysQueuedWhileTheLeaseCannotBeRead(t *testing.T) {
	e := newEnv(t)
	e.f.unread = true
	e.flush()
	e.expect("q", "queued/pending/-")
	if e.expectTimer() != 10*time.Second || e.f.typedCount() != 0 {
		t.Fatal("unreadable")
	}
	e.f.unread = false
	e.flush()
	e.expect("q", "in_flight/ok/r")
}

func TestAnEarlyWakeUpLeavesATimerForTheBackoff(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET next_flush_at=?, flush_retries=1", isoAt(e.clock.Now().Add(5*time.Second)))
	e.flush()
	e.expect("q", "queued/pending/-")
	if left := e.expectTimer(); left > 5*time.Second || e.turn("q").FlushRetries != 1 {
		t.Fatal(left)
	}
}

func TestTheFlushNeverSendsAPromptWhoseAssignmentWasWithdrawn(t *testing.T) {
	for _, status := range turnctl.WithdrawnAssignment {
		e := newEnv(t)
		e.assignment(status)
		e.flush()
		e.expect("q", "failed/failed/-")
		if e.f.typedCount() != 0 {
			t.Fatal(status)
		}
		why := e.scalar("SELECT content FROM messages WHERE turn_id='q' AND role='system'")
		if !strings.Contains(why, "交辦 a ") || (status == "cancelled" && !strings.Contains(why, "已取消（改主意了）")) {
			t.Fatal(why)
		}
	}
	e := newEnv(t)
	e.assignment("delivered")
	e.flush()
	e.expect("q", "in_flight/ok/r")
}

func TestAFlushThatCannotReadLeavesATimer(t *testing.T) {
	e := newEnv(t)
	e.exec("ALTER TABLE runs RENAME TO runs_unreadable")
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expectTimer()
	e.expect("q", "queued/pending/-")
	e.exec("ALTER TABLE runs_unreadable RENAME TO runs")
	e.flush()
	if e.f.typedCount() != 1 {
		t.Fatal("not sent after recovery")
	}

	e = newEnv(t)
	e.exec("ALTER TABLE conversations RENAME TO conversations_unreadable")
	e.flush()
	e.expectTimer()
}

func TestAFlushThatKeepsFailingBacksOffAndStopsOnceItSucceeds(t *testing.T) {
	e := newEnv(t)
	e.exec("ALTER TABLE runs RENAME TO runs_unreadable")
	var secs []int
	for range 8 {
		e.forgetTimer()
		if e.flushErr() == nil {
			t.Fatal("want error")
		}
		secs = append(secs, int(e.expectTimer()/time.Second))
	}
	if !slices.Equal(secs, []int{10, 20, 40, 80, 160, 300, 300, 300}) {
		t.Fatal(secs)
	}
	e.exec("ALTER TABLE runs_unreadable RENAME TO runs")
	e.forgetTimer()
	e.flush()
	if _, armed := e.timerLeft(); armed || e.f.typedCount() != 1 || len(e.s.readFailures) != 0 {
		t.Fatal("not reset")
	}
}

func TestAQueuedPromptWhoseAssignmentCannotBeReadIsNeverSent(t *testing.T) {
	for _, status := range turnctl.WithdrawnAssignment {
		e := newEnv(t)
		e.assignment(status)
		e.exec("ALTER TABLE supervisor_assignments RENAME TO assignments_unreadable")
		if e.flushErr() == nil {
			t.Fatal("want error")
		}
		e.expect("q", "queued/pending/-")
		e.expectTimer()
		e.exec("ALTER TABLE assignments_unreadable RENAME TO supervisor_assignments")
		e.flush()
		e.expect("q", "failed/failed/-")
		if e.f.typedCount() != 0 {
			t.Fatal(status)
		}
	}
}

const loseFailed = "CREATE TRIGGER lost BEFORE UPDATE OF status ON turns WHEN NEW.status = 'failed' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END"

func TestAWithdrawnPromptThatCannotBeRevokedStaysQueued(t *testing.T) {
	e := newEnv(t)
	e.assignment("cancelled")
	e.exec(loseFailed)
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expect("q", "queued/pending/-")
	e.expectTimer()
	e.exec("DROP TRIGGER lost")
	e.flush()
	e.expect("q", "failed/failed/-")
	if e.f.typedCount() != 0 {
		t.Fatal("typed")
	}
}

func TestAnAssignmentCancelledBetweenTheCheckAndTheClaimIsNotClaimed(t *testing.T) {
	e := newEnv(t)
	e.assignment("delivered")
	e.s.beforeClaim = func(ports.BotID) { e.exec("UPDATE supervisor_assignments SET status='cancelled'") }
	e.flush()
	e.expect("q", "queued/pending/-")
	e.s.beforeClaim = nil
	e.flush()
	e.expect("q", "failed/failed/-")
	if e.f.typedCount() != 0 {
		t.Fatal("typed")
	}
}

func TestOnlyAQueuedPromptWithNoLiveRunIsAnOrphan(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if len(e.s.RevokeOrphanedQueuedTurns(ctx, "b", "測試")) != 0 || len(e.s.RevokeAllOrphanedQueuedTurns(ctx)) != 0 {
		t.Fatal("live run")
	}
	e.exec("UPDATE runs SET state='exited'")
	e.f.restart = true
	if len(e.s.RevokeAllOrphanedQueuedTurns(ctx)) != 0 {
		t.Fatal("restart in progress")
	}
	e.f.restart = false
	if got := e.s.RevokeAllOrphanedQueuedTurns(ctx); !slices.Equal(got, []string{"q"}) {
		t.Fatal(got)
	}
	e.expect("q", "failed/failed/-")
	if len(e.s.RevokeAllOrphanedQueuedTurns(ctx)) != 0 {
		t.Fatal("twice")
	}
}

func busyBox(string, bool) (Delivered, error) {
	return Delivered{Kind: NotAttempted, Reason: "composer_busy", Retry: true}, nil
}

func TestAQueuedPromptWaitsForABusyBoxAndGoesOutOnceItClears(t *testing.T) {
	e := newEnv(t)
	e.f.deliver = busyBox
	e.flush()
	e.expect("q", "queued/pending/-")
	e.f.deliver = nil
	e.flush()
	e.expect("q", "queued/pending/-")
	e.clearBackoff()
	e.flush()
	e.expect("q", "in_flight/ok/r")
	if e.f.typedCount() != 1 || !slices.Equal(e.f.armed, []string{"q"}) {
		t.Fatal(e.f.typed, e.f.armed)
	}
}

func TestASoftDeletedBotNeverGetsItsQueuedPromptTyped(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET deleted_at='t'")
	e.flush()
	e.expect("q", "failed/failed/-")
	if e.f.typedCount() != 0 {
		t.Fatal("typed")
	}
}

func TestDeliveryResultsAreRecorded(t *testing.T) {
	for _, c := range []struct {
		name     string
		result   Delivered
		err      error
		want     string
		verified int64
		armed    int
		watched  int
	}{
		{"unverified", Delivered{Kind: Unverified}, nil, "in_flight/ok/r", 0, 1, 0},
		{"handed", Delivered{Kind: Handed}, nil, "in_flight/ok/r", 0, 1, 0},
		{"submitted", Delivered{Kind: Submitted}, nil, "in_flight/ok/r", 1, 1, 0},
		{"unproven", Delivered{Kind: Unproven, Reason: "x"}, nil, "in_flight/unknown/r", 0, 0, 1},
		{"zero value is never a success", Delivered{}, nil, "in_flight/unknown/r", 0, 0, 1},
		{"rpc failure", Delivered{}, errBoom, "in_flight/unknown/r", 0, 0, 1},
		{"agent blocked", Delivered{}, &herdr.HerdrError{Code: "agent_blocked"}, "failed/failed/r", 1, 0, 0},
		{"never provable", Delivered{Kind: NotAttempted, Reason: "prompt_too_long_to_prove"}, nil, "failed/failed/r", 1, 0, 0},
	} {
		e := newEnv(t)
		e.f.deliver = func(string, bool) (Delivered, error) { return c.result, c.err }
		e.flush()
		if got := e.state("q"); got != c.want || e.turn("q").DeliveryVerified != c.verified || len(e.f.armed) != c.armed || len(e.f.watched) != c.watched {
			t.Fatal(c.name, got, e.f.armed, e.f.watched)
		}
	}
}

func TestABoxThatNeverEmptiesEndsInAFailedTurnWithAnExplanation(t *testing.T) {
	for class, limit := range map[string]int64{"user": RetryLimit, "daemon": NoticeRetryLimit} {
		e := newEnv(t)
		e.exec("UPDATE turns SET queue_class=?", class)
		e.f.deliver = func(string, bool) (Delivered, error) {
			return Delivered{Kind: NotAttempted, Reason: "composer_unreadable", Retry: true}, nil
		}
		for n := int64(1); n <= limit; n++ {
			e.flush()
			if turn := e.turn("q"); turn.Status != "queued" || turn.FlushRetries != n || turn.NextFlushAt == nil {
				t.Fatal(class, n, turn.Status, turn.FlushRetries)
			}
			e.flush()
			if e.turn("q").FlushRetries != n {
				t.Fatal("early wake-up spent a retry")
			}
			e.clearBackoff()
		}
		e.f.statuses = nil
		e.flush()
		e.expect("q", "failed/failed/r")
		hint := e.scalar("SELECT content FROM messages WHERE turn_id='q' AND role='system'")
		want := "已停止自動重試"
		if class == "daemon" {
			want = "已放棄"
		}
		if !strings.Contains(hint, want) || e.f.typedCount() != 0 || !slices.Contains(e.f.statuses, "b") {
			t.Fatal(class, hint)
		}
		added := 0
		for {
			event, ready, err := e.ws.Poll()
			if err != nil || ready != nil {
				break
			}
			if string(event.Kind) == "message_added" {
				added++
			}
		}
		if added != 1 {
			t.Fatal("message_added", added)
		}
	}
}

func codexLogWait(e *env) {
	e.exec("UPDATE bots SET kind='codex'")
	e.f.deliver = func(_ string, waited bool) (Delivered, error) {
		if waited {
			return Delivered{Kind: Unverified}, nil
		}
		return Delivered{Kind: NotAttempted, Reason: "codex_log_not_ready", Retry: true}, nil
	}
}

func TestAQueuedCodexPromptWaitsForItsRolloutThenFallsBack(t *testing.T) {
	e := newEnv(t)
	codexLogWait(e)
	for n := int64(1); n <= CodexLogWaitRetries; n++ {
		e.flush()
		if turn := e.turn("q"); turn.Status != "queued" || turn.RolloutWaits != n {
			t.Fatal(n, turn.Status, turn.RolloutWaits)
		}
		e.clearBackoff()
	}
	e.flush()
	e.expect("q", "in_flight/ok/r")
	if e.turn("q").DeliveryVerified != 0 || e.f.typedCount() != 1 {
		t.Fatal("fallback")
	}
}

func TestBusyPutBacksDoNotSpendTheRolloutWaitAndANewSessionStartsOver(t *testing.T) {
	e := newEnv(t)
	codexLogWait(e)
	logWait := e.f.deliver
	e.f.deliver = busyBox
	for range 3 {
		e.flush()
		e.clearBackoff()
	}
	if turn := e.turn("q"); turn.FlushRetries != 3 || turn.RolloutWaits != 0 {
		t.Fatal(turn.FlushRetries, turn.RolloutWaits)
	}
	e.f.deliver = logWait
	e.exec("UPDATE runs SET native_session_id='sess-a'")
	for range 2 {
		e.flush()
		e.clearBackoff()
	}
	if turn := e.turn("q"); turn.RolloutWaits != 2 || *turn.RolloutWaitKey != "r:sess-a" {
		t.Fatal(turn.RolloutWaits)
	}
	e.exec("UPDATE turns SET rollout_waits=9")
	e.exec("UPDATE runs SET native_session_id='sess-c'")
	e.flush()
	if turn := e.turn("q"); turn.Status != "queued" || turn.RolloutWaits != 1 || *turn.RolloutWaitKey != "r:sess-c" {
		t.Fatal(turn.RolloutWaits)
	}
}

func TestABackoffSurvivesARestartAndThePromptGoesOutExactlyOnce(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET next_flush_at=?", isoAt(e.clock.Now().Add(time.Hour)))
	e.restart("boot-2")
	fire := func(bot ports.BotID) { e.s.ScheduleFlushQueued(bot) }
	for pass, want := range []int{1, 0} {
		if n, err := e.s.RearmRetriesWith(context.Background(), fire); err != nil || n != want {
			t.Fatal(pass, n, err)
		}
	}
	if left := e.expectTimer(); left < 55*time.Minute {
		t.Fatal(left)
	}
	e.expect("q", "queued/pending/-")
	e.exec("UPDATE turns SET next_flush_at=?", isoAt(e.clock.Now()))
	if n, err := e.s.RearmRetries(context.Background()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	e.clock.Advance(time.Millisecond)
	eventually(t, "delivery", func() bool { return e.state("q") == "in_flight/ok/r" })
	e.clock.Advance(2 * time.Hour)
	e.tasks.Wait()
	if e.f.typedCount() != 1 {
		t.Fatal(e.f.typedCount())
	}
}

func TestQueuedTurnWakeIsRearmedAfterRestartWhenOwnerReadRecovers(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('done','c','r','web','failed','unknown','t')")
	e.exec("UPDATE conversations SET bot_id=CAST(bot_id AS BLOB)")
	e.exec("ALTER TABLE turns RENAME TO turns_unreadable")
	e.m.EmitTurn(context.Background(), "done")
	e.exec("ALTER TABLE turns_unreadable RENAME TO turns")
	e.restart("boot-2")
	if _, err := e.s.RearmRetries(context.Background()); err == nil {
		t.Fatal("startup must keep its queue-recovery debt while ownership is unreadable")
	}
	e.exec("UPDATE conversations SET bot_id='b'")
	if n, err := e.s.RearmRetries(context.Background()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	e.clock.Advance(time.Millisecond)
	eventually(t, "delivery", func() bool { return e.state("q") == "in_flight/ok/r" })
}

func TestThreeQueueLanesFlushUserFirstAndAwaitsIdleWaits(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET awaits_idle=1, prompt_text='user'")
	for _, lane := range []string{"relay", "daemon"} {
		e.exec("INSERT INTO turns (id,conversation_id,origin,status,delivery,prompt_text,created_at,queue_class,awaits_idle) VALUES (?,'c','web','queued','pending',?,'2020-01-01T00:00:00Z',?,1)", lane, lane, lane)
	}
	e.exec("UPDATE runs SET agent_status='unknown'")
	e.flush()
	if e.f.typedCount() != 0 {
		t.Fatal("unknown is not idle")
	}
	e.exec("UPDATE runs SET agent_status='idle'")
	for _, id := range []string{"q", "relay", "daemon"} {
		e.flush()
		e.expect(id, "in_flight/ok/r")
		e.exec("UPDATE turns SET status='completed' WHERE id=?", id)
	}
	if !slices.Equal(e.f.typed, []string{"user", "relay", "daemon"}) {
		t.Fatal(e.f.typed)
	}
}

func TestAClaudeAwaitsIdleTurnNeedsAnIdleReceipt(t *testing.T) {
	for _, c := range []struct {
		report, receipt ClaudeReport
		want            string
	}{
		{ClaudeUnknown, ClaudeIdle, "queued/pending/-"},
		{ClaudeWorking, ClaudeIdle, "queued/pending/-"},
		{ClaudeIdle, ClaudeWorking, "queued/pending/-"},
		{ClaudeIdle, ClaudeIdle, "in_flight/ok/r"},
		{ClaudeNoReceipt, ClaudeWorking, "in_flight/ok/r"},
	} {
		e := newEnv(t)
		e.exec("UPDATE turns SET awaits_idle=1")
		e.f.report, e.f.receipt = c.report, c.receipt
		e.flush()
		e.expect("q", c.want)
	}
}

func TestAClaimThatCannotBeDeliveredGoesBackOnTheQueue(t *testing.T) {
	for _, why := range []string{"client", "pane"} {
		e := newEnv(t)
		if why == "client" {
			e.f.clientErr = errBoom
		} else {
			e.f.notReady = &PaneNotReady{Reason: "needs_login"}
		}
		e.flush()
		turn := e.turn("q")
		if turn.Status != "queued" || turn.RunID != nil || turn.CompletedAt != nil || turn.FlushRetries != 1 || turn.NextFlushAt == nil {
			t.Fatal(why, turn.Status, turn.FlushRetries)
		}
		e.expectTimer()
		e.f.clientErr, e.f.notReady = nil, nil
		e.clearBackoff()
		e.flush()
		e.expect("q", "in_flight/ok/r")
	}
}

func TestAPromptHeldByAnUnconfirmedStopSpendsNoRetries(t *testing.T) {
	e := newEnv(t)
	e.f.notReady = ports.NewLcConflict("stop_unconfirmed", map[string]any{"retryable": true})
	for range RetryLimit + 2 {
		e.flush()
		turn := e.turn("q")
		if turn.Status != "queued" || turn.RunID != nil || turn.FlushRetries != 0 || turn.NextFlushAt == nil {
			t.Fatal(turn.Status, turn.FlushRetries)
		}
		e.expectTimer()
		e.clearBackoff()
	}
	e.f.notReady = nil
	e.flush()
	e.expect("q", "in_flight/ok/r")
}

func TestAQueuedPromptIsNotClaimedOntoARunThatEndedMidFlush(t *testing.T) {
	e := newEnv(t)
	e.s.beforeClaim = func(ports.BotID) { e.exec("UPDATE runs SET state='exited'") }
	e.flush()
	e.expect("q", "queued/pending/-")
	if e.turn("q").FlushRetries != 0 || e.f.typedCount() != 0 {
		t.Fatal("claimed")
	}
}

func windowAfterClaim(e *env, unreadable bool) {
	e.f.windows = 0
	e.f.window = func(call int) (*ports.WindowHeld, bool) {
		if call == 1 {
			return nil, false
		}
		if unreadable {
			return nil, true
		}
		return &ports.WindowHeld{ExpiresAt: e.clock.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)}, false
	}
}

func TestAWindowSeenAfterTheClaimSpendsNoDeliveryRetry(t *testing.T) {
	for _, seeded := range []int64{0, RetryLimit} {
		for _, unreadable := range []bool{false, true} {
			e := newEnv(t)
			e.exec("UPDATE turns SET flush_retries=?", seeded)
			windowAfterClaim(e, unreadable)
			e.flush()
			turn := e.turn("q")
			if turn.Status != "queued" || turn.RunID != nil || turn.FlushRetries != seeded || turn.NextFlushAt == nil || e.f.typedCount() != 0 {
				t.Fatal(seeded, unreadable, turn.Status, turn.FlushRetries)
			}
			e.expectTimer()
			e.f.window = nil
			e.clearBackoff()
			e.flush()
			e.flush()
			if e.f.typedCount() != 1 {
				t.Fatal(e.f.typedCount())
			}
		}
	}
}

func TestAWindowReleaseThatCannotBeWrittenIsOwed(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET flush_retries=?", RetryLimit)
	e.exec("CREATE TRIGGER lost BEFORE UPDATE OF next_flush_at ON turns BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END")
	windowAfterClaim(e, false)
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expect("q", "in_flight/pending/r")
	e.exec("DROP TRIGGER lost")
	e.f.settle(t)
	e.expect("q", "queued/pending/-")
	if e.turn("q").FlushRetries != RetryLimit || e.f.typedCount() != 0 {
		t.Fatal("spent")
	}
	e.expectTimer()
}

func TestAPromptQueuedBehindAWorkingTurnIsSentOnceAfterARestart(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status='working'")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('busy','c','r','web','in_flight','ok','t')")
	e.flush()
	e.expect("q", "queued/pending/-")
	e.exec("UPDATE turns SET status='completed' WHERE id='busy'")
	e.exec("UPDATE runs SET agent_status='idle'")
	e.restart("boot-2")
	if n, err := e.s.RearmRetriesWith(context.Background(), func(ports.BotID) {}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	e.flush()
	e.flush()
	if e.f.typedCount() != 1 {
		t.Fatal(e.f.typedCount())
	}
}

func TestAPutBackThatLosesToARunExitDoesNotPretendItRequeued(t *testing.T) {
	e := newEnv(t)
	e.f.clientErr = errBoom
	e.s.beforeDefer = func(ports.TurnID) { e.exec("UPDATE turns SET status='failed' WHERE id='q'") }
	e.flush()
	turn := e.turn("q")
	if turn.Status != "failed" || turn.FlushRetries != 0 || turn.NextFlushAt != nil {
		t.Fatal(turn.Status, turn.FlushRetries)
	}
	if _, armed := e.timerLeft(); armed || e.scalar("SELECT COUNT(*) FROM messages") != "0" {
		t.Fatal("pretended")
	}
}

func TestAClaimWhosePutBackCannotBeWrittenIsOwed(t *testing.T) {
	e := newEnv(t)
	e.f.clientErr = errBoom
	e.exec("CREATE TRIGGER lost BEFORE UPDATE OF flush_retries ON turns BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END")
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expect("q", "in_flight/pending/r")
	e.exec("DROP TRIGGER lost")
	e.f.settle(t)
	e.expect("q", "queued/pending/-")
	if e.turn("q").FlushRetries != 1 {
		t.Fatal("retry not counted")
	}
	e.expectTimer()
}

func TestAnUnsendablePromptWhoseFailureCannotBeWrittenIsOwed(t *testing.T) {
	e := newEnv(t)
	e.f.deliver = func(string, bool) (Delivered, error) {
		return Delivered{Kind: NotAttempted, Reason: "prompt_too_long_to_prove"}, nil
	}
	e.exec(loseFailed)
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expect("q", "in_flight/pending/r")
	e.exec("DROP TRIGGER lost")
	e.f.settle(t)
	e.expect("q", "failed/failed/r")
	if !strings.Contains(e.scalar("SELECT content FROM messages WHERE turn_id='q'"), "prompt_too_long_to_prove") || e.f.typedCount() != 0 {
		t.Fatal("note")
	}
}

func TestAnEmptyQueuedPromptIsFailedAndRetriedWhenItCannotBeDropped(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET prompt_text='   '")
	e.exec(loseFailed)
	if e.flushErr() == nil {
		t.Fatal("want error")
	}
	e.expect("q", "queued/pending/-")
	e.expectTimer()
	e.exec("DROP TRIGGER lost")
	e.flush()
	e.expect("q", "failed/pending/-")
}

func TestARelayDenialWithdrawsThePrompt(t *testing.T) {
	e := newEnv(t)
	e.f.denial = ptr("不准")
	e.flush()
	e.expect("q", "failed/failed/-")
	if e.f.typedCount() != 0 {
		t.Fatal("typed")
	}
}

func TestAHandedOffProjectKeepsItsQueue(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE projects SET handed_off_to='mac'")
	e.flush()
	e.expect("q", "queued/pending/-")
	if exit, proof := e.s.MarkRunExited(context.Background(), "r", "pane exited"); exit != ExitAlreadyEnded || proof != nil {
		t.Fatal(exit)
	}
}

func TestAUsersPromptWaitingForIdleIsNotHeldByTheInterruptGrace(t *testing.T) {
	for _, c := range []struct {
		awaitsIdle int
		class      string
		held       bool
	}{
		{1, ports.QueueClassUser.String(), false},
		{0, ports.QueueClassUser.String(), true},
		{1, ports.QueueClassRelay.String(), true},
	} {
		e := newEnv(t)
		e.exec("UPDATE turns SET awaits_idle=?, queue_class=?", c.awaitsIdle, c.class)
		e.f.grace = 40 * time.Second
		e.flush()
		if held := e.f.typedCount() == 0; held != c.held {
			t.Fatalf("%+v: held=%v", c, held)
		}
		if c.held {
			e.expect("q", "queued/pending/-")
			if left := e.expectTimer(); left != 40*time.Second {
				t.Fatal(left)
			}
		}
	}
}

func TestAUserStopWithdrawsOnlyThePromptsWaitingForTheBotToStart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	withdraw := func() (withdrawn []stop.Withdrawn) {
		if err := e.s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
			withdrawn, err = e.s.WithdrawWaitingTx(ctx, q, "b")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return withdrawn
	}
	if got := withdraw(); len(got) != 0 {
		t.Fatal(got)
	}
	e.expect("q", "queued/pending/-")
	e.exec("UPDATE turns SET awaits_start=1")
	withdrawn := withdraw()
	if len(withdrawn) != 1 || withdrawn[0].TurnID != "q" || withdrawn[0].Revoked.BotID != "b" || withdrawn[0].Revoked.Message.Content != stopWhy {
		t.Fatal(withdrawn)
	}
	e.expect("q", "failed/failed/-")
}

func TestQueuedWorkWaitsForTheEndOfPhoneModeAndGoesOutOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	on := true
	e.s.d.OnPhone = func(ports.BotID) bool { return on }
	e.flush()
	e.expect("q", "queued/pending/-")
	e.exec("UPDATE runs SET state='exited'")
	if len(e.s.RevokeAllOrphanedQueuedTurns(ctx)) != 0 {
		t.Fatal("the queue was dropped between the phone run and the normal run")
	}
	e.exec("UPDATE runs SET state='running'")
	on = false
	e.flush()
	e.flush()
	if e.f.typedCount() != 1 {
		t.Fatal("typed", e.f.typedCount())
	}
}
