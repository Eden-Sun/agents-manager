package controller

import (
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func (e *env) queuedAssignment(bot, crid string, age time.Duration) store.Assignment {
	e.t.Helper()
	a := e.assign(crid, bot, "做這件事")
	conv := "c-" + bot
	e.exec("INSERT OR IGNORE INTO conversations (id,bot_id,created_at) VALUES (?,?,?)", conv, bot, db.Now())
	turn := db.NewULID()
	e.exec(`INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at, prompt_text, queue_class)
             VALUES (?,?,NULL,'web','queued','pending',?,?,'做這件事','relay')`, turn, conv, crid, isoAt(e.c.now().Add(-age)))
	if _, err := store.MarkDelivered(e.ctx, e.s, a.ID, turn, "queued"); err != nil {
		e.t.Fatal(err)
	}
	return e.get(a.ID)
}

func (e *env) turnStatus(id string) string { return e.str("SELECT status FROM turns WHERE id=?", id) }

func TestAQueueThatNeverFlushesEndsUpBlockedAndVisible(t *testing.T) {
	e := newEnv(t, "")
	fresh := e.queuedAssignment("w1", "crid-q", time.Minute)
	e.c.BlockStaleQueues(e.ctx)
	if e.get(fresh.ID).Status != "delivered" {
		t.Fatal("fresh stays")
	}
	e.exec("UPDATE turns SET created_at=? WHERE client_request_id='crid-q'", isoAt(e.c.now().Add(-45*time.Minute)))
	e.c.BlockStaleQueues(e.ctx)
	a := e.get(fresh.ID)
	if a.Status != "blocked" || a.Error == nil || !strings.Contains(*a.Error, "排進佇列") {
		t.Fatalf("%+v", a)
	}
	turn := *a.TurnID
	if e.turnStatus(turn) != "failed" || e.str("SELECT delivery FROM turns WHERE id=?", turn) != "failed" {
		t.Error("turn revoked")
	}
	why := e.str("SELECT content FROM messages WHERE turn_id=? AND role='system'", turn)
	if !strings.Contains(why, "blocked") || !strings.Contains(why, "排進佇列") {
		t.Error(why)
	}
	if e.str("SELECT kind FROM supervisor_inbox WHERE assignment_id=?", a.ID) != "assignment_undeliverable" {
		t.Error("kind")
	}
	p := payloadObject(e.str("SELECT payload_json FROM supervisor_inbox WHERE assignment_id=?", a.ID))
	if p["revoked_turn_id"] != turn || !strings.Contains(p["hint"].(string), "不會再送") {
		t.Error(p)
	}
	if len(e.turns.announced) != 1 || e.turns.announced[0] != turn {
		t.Error("announced")
	}
	e.c.BlockStaleQueues(e.ctx)
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE assignment_id=?", a.ID) != 1 {
		t.Error("once")
	}
}

func TestTheFuseLeavesADispatchHeldForQuotaAloneWhileTheHoldHasAnEnd(t *testing.T) {
	e := newEnv(t, "")
	a := e.queuedAssignment("w1", "crid-quota", 45*time.Minute)
	turn := *a.TurnID
	soon := isoAt(e.c.now().Add(2 * time.Hour))
	e.turns.blocking[turn] = &quota.LimitHit{Message: "You've hit your session limit", Until: &soon}
	e.c.BlockStaleQueues(e.ctx)
	if e.get(a.ID).Status != "delivered" {
		t.Fatal("撞限有盡頭：留給 flush")
	}
	delete(e.turns.blocking, turn)
	e.quota.held["w1"] = true
	e.c.BlockStaleQueues(e.ctx)
	if e.get(a.ID).Status != "delivered" {
		t.Fatal("馬上要送的不撤")
	}
	e.quota.held["w1"] = false
	week := isoAt(e.c.now().Add(6 * 24 * time.Hour))
	e.turns.blocking[turn] = &quota.LimitHit{Message: "You've hit your weekly limit", Until: &week}
	e.c.BlockStaleQueues(e.ctx)
	r := e.get(a.ID)
	if r.Status != "blocked" || !strings.Contains(*r.Error, "排進佇列") || !strings.Contains(*r.Error, "沒有額度") || strings.Contains(*r.Error, "空檔") {
		t.Fatalf("%+v %v", r, r.Error)
	}
}

func TestTheFuseDoesNotBlockAnAssignmentWhosePromptWasJustClaimed(t *testing.T) {
	e := newEnv(t, "")
	a := e.queuedAssignment("w1", "crid-q", time.Hour)
	turn := *a.TurnID
	e.exec("UPDATE turns SET status='in_flight' WHERE id=?", turn)
	r, err := e.c.revokeAndBlock(e.ctx, a.ID, turn, "why", "text", nil)
	if err != nil || r != nil {
		t.Fatalf("撤不到: %v %v", r, err)
	}
	if e.get(a.ID).Status != "delivered" || e.turnStatus(turn) != "in_flight" {
		t.Error("nothing moves")
	}
	e.c.BlockStaleQueues(e.ctx)
	if e.get(a.ID).Status != "delivered" || e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE assignment_id=? AND kind='assignment_undeliverable'", a.ID) != 0 {
		t.Error("the fuse leaves it")
	}
}

func TestTheFuseLeavesTheTurnAloneWhenTheAssignmentWasDecidedFirst(t *testing.T) {
	e := newEnv(t, "")
	a := e.queuedAssignment("w1", "crid-q", time.Hour)
	turn := *a.TurnID
	e.set(a.ID, "status=?", "cancelled")
	r, err := e.c.revokeAndBlock(e.ctx, a.ID, turn, "why", "text", nil)
	if err != nil || r != nil {
		t.Fatalf("已經不是 delivered，不標: %v %v", r, err)
	}
	if e.get(a.ID).Status != "cancelled" || e.turnStatus(turn) != "queued" {
		t.Error("撤銷跟著回滾")
	}
	if e.num("SELECT COUNT(*) FROM messages WHERE turn_id=?", turn) != 0 {
		t.Error("the revoke note rolls back too")
	}
}

func TestTheFuseBlockAndItsNotificationLandTogether(t *testing.T) {
	e := newEnv(t, "CREATE TABLE qb_fault (id INTEGER PRIMARY KEY); CREATE TRIGGER no_queue_blocked_event BEFORE INSERT ON supervisor_inbox WHEN NEW.kind='assignment_undeliverable' AND EXISTS (SELECT 1 FROM qb_fault) BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END;")
	a := e.queuedAssignment("w1", "crid-q", time.Hour)
	turn := *a.TurnID
	e.exec("INSERT INTO qb_fault (id) VALUES (1)")
	e.c.BlockStaleQueues(e.ctx)
	if e.get(a.ID).Status != "delivered" || e.turnStatus(turn) != "queued" {
		t.Fatal("通知寫不進去：不標 blocked、撤銷跟著回滾")
	}
	e.exec("DELETE FROM qb_fault")
	e.c.BlockStaleQueues(e.ctx)
	if e.get(a.ID).Status != "blocked" || e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='assignment_undeliverable' AND assignment_id=?", a.ID) != 1 {
		t.Fatal("blocked with one notice")
	}
}

func TestAQuotaResendRevokesTheOldPromptIfItIsStillQueued(t *testing.T) {
	e := newEnv(t, "")
	a := e.queuedAssignment("w1", "crid-q", time.Minute)
	old := *a.TurnID
	e.exec("UPDATE supervisor_assignments SET status='quota_blocked', resume_at=? WHERE id=?", e.ago(1), a.ID)
	e.c.ResumeQuotaBlocked(e.ctx)
	if len(e.turns.revoked) != 1 || e.turns.revoked[0] != old {
		t.Fatal("舊的撤掉")
	}
	if e.get(a.ID).Status == "quota_blocked" {
		t.Error("照常重送")
	}
}

func TestAQuotaResendWaitsWhileTheOldPromptCannotBeRevoked(t *testing.T) {
	e := newEnv(t, "")
	a := e.queuedAssignment("w1", "crid-q", time.Minute)
	old := *a.TurnID
	e.exec("UPDATE supervisor_assignments SET status='quota_blocked', resume_at=? WHERE id=?", e.ago(1), a.ID)
	e.turns.revokeErr = errBoom
	e.c.ResumeQuotaBlocked(e.ctx)
	r := e.get(a.ID)
	if r.Status != "quota_blocked" || r.TurnID == nil || *r.TurnID != old || e.turns.promptCount() != 0 {
		t.Fatal("撤不掉：這一拍不重送、turn_id 不清")
	}
	e.turns.revokeErr = nil
	e.c.ResumeQuotaBlocked(e.ctx)
	if e.get(a.ID).Status == "quota_blocked" {
		t.Error("撤掉之後照常重送")
	}
}

func TestAQueueThatFlushedInTimeIsLeftAlone(t *testing.T) {
	e := newEnv(t, "")
	a := e.queuedAssignment("w1", "crid-q", time.Hour)
	e.exec("UPDATE turns SET status='in_flight' WHERE client_request_id='crid-q'")
	e.c.BlockStaleQueues(e.ctx)
	if e.get(a.ID).Status != "delivered" {
		t.Error("flushed in time")
	}
}

func (e *env) holdWindow() string {
	until := isoAt(e.c.now().Add(900 * time.Second))
	e.maint.held = &ports.WindowHeld{Resource: "restart", Owner: "owner", Fence: 1, ExpiresAt: until}
	return until
}

func TestReleasingTheWindowSendsHeldWorkOnTheNextPass(t *testing.T) {
	e := newEnv(t, "")
	until := e.holdWindow()
	a := e.assign("held-1", "w1", "do it")
	e.c.Dispatch(e.ctx, a.ID)
	held := e.get(a.ID)
	if held.Status != "queued" || held.NextAttemptAt == nil || *held.NextAttemptAt != until || *held.Error != pauseNote(until) || held.Attempts != 0 {
		t.Fatalf("held: %+v", held)
	}
	e.c.DrainQueue(e.ctx)
	if e.get(a.ID).NextAttemptAt == nil {
		t.Fatal("a window still held keeps its holds")
	}
	e.maint.held = nil
	e.c.DrainQueue(e.ctx)
	if e.get(a.ID).Status != "delivered" {
		t.Fatal("下一輪直接派送")
	}
}

func TestAnUnreadableRestartLeaseKeepsTheAssignmentQueuedAndUndispatched(t *testing.T) {
	e := conflictEnv(t, "")
	e.holdWindow()
	a := e.assign("unreadable-1", "w1", "做 X")
	e.maint.unreadable = true
	e.c.Dispatch(e.ctx, a.ID)
	r := e.get(a.ID)
	if r.Status != "queued" || r.Attempts != 0 || r.ConflictSince != nil || r.NextAttemptAt == nil || e.turns.promptCount() != 0 {
		t.Fatalf("fail closed: %+v", r)
	}
	e.maint.unreadable = false
	e.set(a.ID, "next_attempt_at=?", nil)
	e.c.Dispatch(e.ctx, a.ID)
	r = e.get(a.ID)
	if r.Status != "queued" || r.Attempts != 0 || !strings.HasPrefix(*r.Error, "restart window held until") {
		t.Fatalf("held by the window: %+v", r)
	}
	e.maint.held = nil
	e.set(a.ID, "next_attempt_at=?", nil)
	e.c.Dispatch(e.ctx, a.ID)
	if r := e.get(a.ID); !strings.Contains(*r.Error, "no active run") {
		t.Fatalf("走過閘門了: %v", *r.Error)
	}
}

func TestDrainQueueKeepsTheHoldsWhenItCannotTellWhetherTheWindowIsStillHeld(t *testing.T) {
	e := newEnv(t, "")
	until := e.holdWindow()
	a := e.assign("unreadable-2", "w1", "做 X")
	if err := store.Hold(e.ctx, e.s, a.ID, until, pauseNote(until)); err != nil {
		t.Fatal(err)
	}
	e.maint.unreadable = true
	e.c.DrainQueue(e.ctx)
	r := e.get(a.ID)
	if r.NextAttemptAt == nil || *r.NextAttemptAt != until || !strings.HasPrefix(*r.Error, "restart window held until") || r.Attempts != 0 {
		t.Fatalf("hold 還在: %+v", r)
	}
}

func TestAHoldOutlivingItsWindowIsNotWaitedOut(t *testing.T) {
	e := newEnv(t, "")
	until := e.holdWindow()
	a := e.assign("held-3", "w1", "do it")
	if err := store.Hold(e.ctx, e.s, a.ID, until, pauseNote(until)); err != nil {
		t.Fatal(err)
	}
	e.maint.held = nil
	e.c.DrainQueue(e.ctx)
	if e.get(a.ID).Status == "queued" {
		t.Error("expired window: sent on this pass")
	}
}
