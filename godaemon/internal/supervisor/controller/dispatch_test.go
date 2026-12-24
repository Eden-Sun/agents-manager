package controller

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func noActiveRun(promptCall) (ports.PromptOut, error) {
	return ports.PromptOut{}, &ports.LcError{Kind: ports.LcConflict, Message: "bot has no active run", Body: map[string]any{"error": "conflict", "reason": "bot has no active run"}}
}

func (e *env) ago(mins int) string {
	return e.c.now().Add(-time.Duration(mins) * time.Minute).UTC().Format(time.RFC3339)
}

func (e *env) set(id, assign string, v any) {
	e.t.Helper()
	e.exec("UPDATE supervisor_assignments SET "+assign+" WHERE id=?", v, id)
}

func conflictEnv(t *testing.T, seed string) *env {
	e := newEnv(t, seed)
	e.turns.reply = noActiveRun
	return e
}

func TestAnAssignmentThatNeverLandsBecomesVisibleInsteadOfRetryingForever(t *testing.T) {
	e := conflictEnv(t, "")
	a := e.assign("stuck", "w1", "做 X")
	e.exec("UPDATE supervisor_assignments SET created_at=?, attempts=9 WHERE id=?", isoAt(e.c.now().Add(-45*time.Minute)), a.ID)
	a = e.get(a.ID)

	e.c.undeliverable(e.ctx, a, "2026-09-16T11:00:00Z", "turn_in_flight: a turn is already in flight", "從 2026-09-16T11:00:00Z 起超過 30 分鐘一直送不進去")

	after := e.get(a.ID)
	if after.Status != "blocked" || !after.IsOpen() || after.NextAttemptAt != nil {
		t.Fatalf("blocked, still open, no retry: %+v", after)
	}
	if after.Error == nil || !strings.Contains(*after.Error, "turn_in_flight") || !strings.Contains(*after.Error, "2026-09-16T11:00:00Z") {
		t.Errorf("error %v", after.Error)
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='assignment_undeliverable' AND assignment_id=?", a.ID) != 1 {
		t.Error("AGM 要看得到")
	}
	e.set(a.ID, "status=?", "cancelled")
	e.c.undeliverable(e.ctx, a, "2026-09-16T11:00:00Z", "again", "x")
	if e.get(a.ID).Status != "cancelled" {
		t.Error("a cancelled row is left alone")
	}
}

func TestEightMinutesOf409sLeavesTheUpstreamRetryBudgetUntouched(t *testing.T) {
	e := conflictEnv(t, "")
	a := e.assign("busy-1", "w1", "做 X")
	for round := int64(1); round <= 5; round++ {
		e.set(a.ID, "next_attempt_at=NULL, error=?", "")
		e.c.Dispatch(e.ctx, a.ID)
		r := e.get(a.ID)
		if r.Status != "queued" || r.BusyRounds != round || r.Attempts != 0 {
			t.Fatalf("round %d: %+v", round, r)
		}
	}
	r := e.get(a.ID)
	if !upstreamRetriesLeft(r.Attempts) || r.ConflictSince == nil {
		t.Error("upstream budget intact and the clock fuse running")
	}
}

func TestAnAssignmentThatKeepsMissingItsTurnGivesUpOnRoundsEvenWithoutTheClock(t *testing.T) {
	e := conflictEnv(t, "")
	a := e.assign("busy-2", "w1", "做 X")
	e.exec("UPDATE supervisor_assignments SET busy_rounds=?, conflict_since=NULL WHERE id=?", conflictMaxRounds-1, a.ID)
	e.c.Dispatch(e.ctx, a.ID)
	r := e.get(a.ID)
	if r.Status != "blocked" || r.Error == nil || !strings.Contains(*r.Error, "上限 20 輪") {
		t.Fatalf("%+v %v", r, r.Error)
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='assignment_undeliverable' AND assignment_id=?", a.ID) != 1 {
		t.Error("notified")
	}
}

func TestWaitingOnQuotaOrAWindowDoesNotCountAsFailingToDeliver(t *testing.T) {
	e := conflictEnv(t, "")
	a := e.assign("fuse-1", "w1", "做 X")
	e.set(a.ID, "created_at=?", e.ago(300))
	e.c.Dispatch(e.ctx, a.ID)
	r := e.get(a.ID)
	if r.Status != "queued" || r.ConflictSince == nil || r.Error == nil || !strings.Contains(*r.Error, "no active run") {
		t.Fatalf("first 409 starts the clock: %+v", r)
	}
	e.set(a.ID, "conflict_since=?", e.ago(40))
	if _, err := store.ParkQuotaBlocked(e.ctx, e.s, a.ID, e.ago(-60), "撞限", "qb:fuse-1", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if e.get(a.ID).ConflictSince != nil {
		t.Error("進 quota_blocked 就結束這一輪")
	}
	if _, err := store.ResumeQuotaBlocked(e.ctx, e.s, a.ID, "qr:fuse-1", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	e.c.Dispatch(e.ctx, a.ID)
	if e.get(a.ID).Status != "queued" {
		t.Error("恢復後第一個 409 不是放棄的理由")
	}
	e.set(a.ID, "conflict_since=?", e.ago(40))
	if err := store.Hold(e.ctx, e.s, a.ID, e.ago(-5), pauseNote(e.ago(-5))); err != nil {
		t.Fatal(err)
	}
	if e.get(a.ID).ConflictSince != nil {
		t.Error("被窗口 hold 的時間不算送不進去")
	}
	e.set(a.ID, "next_attempt_at=NULL, error=?", "x")
	e.c.Dispatch(e.ctx, a.ID)
	if e.get(a.ID).Status != "queued" {
		t.Error("still queued")
	}
}

func TestARealStreakStillBlowsTheFuseWithAnHonestNoteAndAUsableHint(t *testing.T) {
	e := conflictEnv(t, "")
	a := e.assign("fuse-2", "w1", "做 X")
	e.c.Dispatch(e.ctx, a.ID)
	since := e.ago(31)
	e.set(a.ID, "conflict_since=?, next_attempt_at=NULL", since)
	e.c.Dispatch(e.ctx, a.ID)
	r := e.get(a.ID)
	if r.Status != "blocked" {
		t.Fatal(r.Status)
	}
	note := *r.Error
	if !strings.Contains(note, "no active run") || !strings.Contains(note, since) || strings.Contains(note, "一直在回合中") {
		t.Error(note)
	}
	p := payloadObject(e.str("SELECT payload_json FROM supervisor_inbox WHERE kind='assignment_undeliverable' AND assignment_id=?", a.ID))
	hint, _ := p["hint"].(string)
	if !strings.Contains(hint, "--decision followup") || !strings.Contains(hint, "新的 id") || p["conflict_since"] != since {
		t.Errorf("%v", p)
	}
}

func TestTheUndeliverableBlockAndItsNotificationLandTogether(t *testing.T) {
	e := conflictEnv(t, "CREATE TABLE undeliv_fault (id INTEGER PRIMARY KEY); CREATE TRIGGER no_undeliverable_event BEFORE INSERT ON supervisor_inbox WHEN NEW.kind='assignment_undeliverable' AND EXISTS (SELECT 1 FROM undeliv_fault) BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END;")
	a := e.assign("fuse-atomic", "w1", "做 X")
	e.c.Dispatch(e.ctx, a.ID)
	e.set(a.ID, "conflict_since=?, next_attempt_at=NULL", e.ago(31))
	e.exec("INSERT INTO undeliv_fault (id) VALUES (1)")
	e.c.Dispatch(e.ctx, a.ID)
	if e.get(a.ID).Status != "queued" {
		t.Fatal("通知寫不進去：不標 blocked，留著下一輪重來")
	}
	e.exec("DELETE FROM undeliv_fault")
	e.set(a.ID, "next_attempt_at=?", nil)
	e.c.Dispatch(e.ctx, a.ID)
	if e.get(a.ID).Status != "blocked" || e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='assignment_undeliverable' AND assignment_id=?", a.ID) != 1 {
		t.Fatal("blocked with one notice")
	}
}

func TestADeliveryEndsTheStreak(t *testing.T) {
	e := newEnv(t, "")
	a := e.assign("fuse-3", "w1", "做 X")
	e.set(a.ID, "conflict_since=?", e.ago(20))
	e.c.Dispatch(e.ctx, a.ID)
	r := e.get(a.ID)
	if r.Status != "delivered" || r.ConflictSince != nil || r.TurnID == nil || *r.TurnID != "turn-"+a.DispatchCRID() {
		t.Fatalf("%+v", r)
	}
	call := e.turns.prompts[0]
	if call.From == nil || *call.From != "patrol" || call.Class != ports.QueueClassRelay || call.Text != "做 X" {
		t.Errorf("attributed to the manager, relay class: %+v", call)
	}
	if len(e.ev.list) == 0 || e.ev.list[len(e.ev.list)-1]["status"] != "delivered" {
		t.Error("emits delivered")
	}
}

func TestQueuingANoticeIsNotAFailureAndDoesNotCloseIt(t *testing.T) {
	e := newEnv(t, "")
	a := e.queuedAssignment("w1", "crid-q", 10*time.Second)
	e.set(a.ID, "expects_review=?", 0)
	e.c.OnTurnDone(e.ctx, *a.TurnID, "queued")
	r := e.get(a.ID)
	if r.Status != "delivered" || r.Delivery == nil || *r.Delivery != "queued" || r.CompletedAt != nil || r.Error != nil {
		t.Fatalf("還在排隊，不是結案: %+v", r)
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='assignment_failed'") != 0 {
		t.Fatal("排隊不推 assignment_failed")
	}
	e.c.OnTurnDone(e.ctx, *a.TurnID, "completed")
	r = e.get(a.ID)
	if r.Status != "completed" || r.CompletedAt == nil {
		t.Fatalf("%+v", r)
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE assignment_id=? AND kind='assignment_noticed'", a.ID) != 1 || e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE assignment_id=? AND kind='assignment_failed'", a.ID) != 0 {
		t.Fatal("noticed, not failed")
	}
}

func TestAQueuedEventNeverWakesAnyone(t *testing.T) {
	if health.RouteEvent("assignment_queued", map[string]any{"needs_review": false}, nil).Wake {
		t.Fatal("wake")
	}
}

func TestABotThatCannotBeReadDoesNotGetItsQueuedAssignmentRevoked(t *testing.T) {
	e := newEnv(t, "")
	a := e.queuedAssignment("w1", "crid-q", 45*time.Minute)
	turn := *a.TurnID
	e.exec("UPDATE bots SET fast='not-a-number' WHERE id='w1'")
	if _, err := e.c.bot(e.ctx, "w1"); err == nil {
		t.Fatal("前提：這一列真的讀不出來")
	}
	e.c.BlockStaleQueues(e.ctx)
	if e.get(a.ID).Status != "delivered" || e.turnStatus(turn) != "queued" || e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE assignment_id=?", a.ID) != 0 {
		t.Fatal("讀不到 bot 的那一拍什麼都不該寫")
	}
}

func TestATargetThatBecameARoleIsHandedBackNotPrompted(t *testing.T) {
	e := newEnv(t, "")
	e.configureResponder()
	a := e.assign("role-606", "resp", "做 X")
	e.c.Dispatch(e.ctx, a.ID)
	r := e.get(a.ID)
	if r.Status == "queued" || r.Status == "delivered" || e.turns.promptCount() != 0 {
		t.Fatalf("角色 handoff 不得 prompt 進角色 pane: %+v", r)
	}
	if r.Error == nil || !strings.Contains(*r.Error, "AGM role") {
		t.Fatalf("%v", r.Error)
	}
}

func TestAConfiguredResponderIsTheRelaySenderAndAnUnconfiguredOneFallsBackToPatrol(t *testing.T) {
	e := newEnv(t, "")
	a := e.assign("attribution-empty-607", "w1", "做 X")
	e.c.Dispatch(e.ctx, a.ID)
	if c := e.turns.prompts[0]; c.From == nil || *c.From != "patrol" {
		t.Fatalf("patrol fallback: %+v", c)
	}
	e.configureResponder()
	b := e.assign("attribution-read-607", "w2", "做 Y")
	e.c.Dispatch(e.ctx, b.ID)
	if c := e.turns.prompts[1]; c.From == nil || *c.From != "resp" {
		t.Fatalf("responder attribution: %+v", c)
	}
}

func TestDispatchPromptThatNeverReturnsTimesOutAndFreesTheLock(t *testing.T) {
	e := newEnv(t, "")
	e.c.d.PromptTimeout = 100 * time.Millisecond
	e.turns.blockCtx = true
	a := e.assign("hang-1", "w1", "做 X")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		e.c.lockedDispatch(e.ctx, a.ID)
	}()
	time.Sleep(20 * time.Millisecond)
	go func() {
		defer wg.Done()
		e.c.lockedDispatch(e.ctx, a.ID)
	}()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("dispatches kept waiting after the prompt timeout")
	}

	r := e.get(a.ID)
	if r.Status == "delivered" || r.TurnID != nil {
		t.Fatalf("timed-out prompt recorded as delivered: %+v", r)
	}
	if got := e.turns.promptCount(); got != 2 {
		t.Fatalf("prompt calls = %d, want 2 (both timed out)", got)
	}

	e.turns.blockCtx = false
	e.c.lockedDispatch(e.ctx, a.ID)
	r = e.get(a.ID)
	if r.Status != "delivered" {
		t.Fatalf("status = %q, want delivered", r.Status)
	}
	if got := e.turns.promptCount(); got != 3 {
		t.Fatalf("prompt calls = %d, want 3 (only the last attempt delivered)", got)
	}
}
