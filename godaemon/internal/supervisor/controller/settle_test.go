package controller

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func (e *env) finishedTurn(bot, crid, status string, reply *string, expectsReview bool, age time.Duration) (store.Assignment, string) {
	e.t.Helper()
	a := e.assign(crid, bot, "做這件事")
	if !expectsReview {
		e.exec("UPDATE supervisor_assignments SET expects_review=0 WHERE id=?", a.ID)
	}
	conv := "c-" + bot
	e.exec("INSERT OR IGNORE INTO conversations (id,bot_id,created_at) VALUES (?,?,?)", conv, bot, db.Now())
	turn := db.NewULID()
	e.exec("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES (?,?,(SELECT id FROM runs WHERE id='run-'||?),'web',?,'ok',?,?)",
		turn, conv, bot, status, isoAt(e.c.now().Add(-age)), db.Now())
	if reply != nil {
		e.fillReply(turn, *reply)
	}
	if _, err := store.MarkDelivered(e.ctx, e.s, a.ID, turn, "ok"); err != nil {
		e.t.Fatal(err)
	}
	return e.get(a.ID), turn
}

func (e *env) fillReply(turn, reply string) {
	e.exec("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) SELECT ?,conversation_id,id,'assistant',?,'hook',? FROM turns WHERE id=?", db.NewULID(), reply, db.Now(), turn)
}

func (e *env) inbox(id string) []map[string]any {
	e.t.Helper()
	var out []map[string]any
	if err := e.s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(e.ctx, "SELECT kind, payload_json FROM supervisor_inbox WHERE assignment_id=? ORDER BY created_at, id", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k, p string
			if err := rows.Scan(&k, &p); err != nil {
				return err
			}
			m := payloadObject(p)
			m["__kind"] = k
			out = append(out, m)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) runOf(bot, turnError string) {
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,turn_error,started_at) VALUES ('run-'||?,?,'running','idle',NULLIF(?,''),?)", bot, bot, turnError, db.Now())
}

func TestAHookThatFillsBeforeTheSettleUpgradesTheStatusWithoutASecondEvent(t *testing.T) {
	e := newEnv(t, "")
	a, turn := e.finishedTurn("w1", "crid-late", "completed_fallback", nil, true, 0)
	e.exec("UPDATE turns SET status='completed' WHERE id=?", turn)
	e.fillReply(turn, "做完了，abc123 已推")

	e.c.OnTurnDone(e.ctx, turn, "completed_fallback")
	e.c.LateReplyForTurn(e.ctx, turn, "completed_fallback")

	r := e.get(a.ID)
	if r.Result == nil || *r.Result != "做完了，abc123 已推" || r.TurnStatus == nil || *r.TurnStatus != "completed" || r.EvidenceComplete == nil || *r.EvidenceComplete != 1 {
		t.Fatalf("%+v", r)
	}
	if len(e.inbox(a.ID)) != 1 {
		t.Error("回覆已經跟著結算那則出去了")
	}
}

func TestAClosedNoticeGetsItsLateReplyRecordedWithoutWakingAnyone(t *testing.T) {
	e := newEnv(t, "")
	a, turn := e.finishedTurn("w1", "crid-late", "completed_fallback", nil, false, 0)
	e.c.OnTurnDone(e.ctx, turn, "completed_fallback")
	if e.get(a.ID).Status != "completed" {
		t.Fatal("closed")
	}
	e.exec("UPDATE turns SET status='completed' WHERE id=?", turn)
	e.fillReply(turn, "收到")
	e.c.LateReplyForTurn(e.ctx, turn, "completed")

	if r := e.get(a.ID); r.Result == nil || *r.Result != "收到" {
		t.Fatal("recorded")
	}
	ev := e.inbox(a.ID)
	last := ev[len(ev)-1]
	if last["__kind"] != "assignment_noticed" || last["late_reply"] != true || last["needs_review"] != false {
		t.Fatalf("%v", last)
	}
	if health.RouteEvent("assignment_noticed", last, nil).Wake {
		t.Error("通知的遲到回覆不叫醒人")
	}
}

func TestReconcileWritesBackALateReplyWhoseEventWasMissed(t *testing.T) {
	e := newEnv(t, "")
	a, turn := e.finishedTurn("w1", "crid-late", "completed_fallback", nil, true, 0)
	e.c.OnTurnDone(e.ctx, turn, "completed_fallback")
	if e.get(a.ID).Result != nil {
		t.Fatal("no result yet")
	}
	e.exec("UPDATE turns SET status='completed' WHERE id=?", turn)
	e.fillReply(turn, "真正的回覆")
	e.c.Reconcile(e.ctx)
	e.c.Reconcile(e.ctx)

	r := e.get(a.ID)
	if r.Status != "awaiting_review" || r.Result == nil || *r.Result != "真正的回覆" {
		t.Fatalf("%+v", r)
	}
	ev := e.inbox(a.ID)
	if len(ev) != 2 || ev[1]["result"] != "真正的回覆" {
		t.Fatalf("結算＋結果到了，重跑不會多推：%v", ev)
	}
}

func (e *env) accountHit() {
	e.quota.setHit("w1", hitUntil(sp("2999-01-01T00:00:00Z")))
	e.quota.hits["w1"].Message = sessionBanner
}

func TestATurnThatAnsweredIsSettledEvenWhileTheAccountIsBlocked(t *testing.T) {
	e := newEnv(t, "")
	e.runOf("w1", "")
	e.accountHit()
	a, turn := e.finishedTurn("w1", db.NewULID(), "completed", sp("改好了，測試也過了。"), true, 40*time.Minute)
	e.c.OnTurnDone(e.ctx, turn, "completed")
	r := e.get(a.ID)
	if r.Status != "awaiting_review" || r.Result == nil || *r.Result != "改好了，測試也過了。" || r.QuotaRetries != 0 {
		t.Fatalf("做完的工作照常交出去: %+v", r)
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='assignment_quota_blocked'") != 0 {
		t.Error("not parked")
	}
}

func TestATurnTheLimitCutShortStillWaitsForQuota(t *testing.T) {
	for _, c := range []struct {
		status, turnError string
		reply             *string
	}{
		{"failed", "", nil},
		{"completed", "", sp(sessionBanner)},
		{"completed", sessionBanner, sp("我先看一下")},
	} {
		e := newEnv(t, "")
		e.runOf("w1", c.turnError)
		e.accountHit()
		a, turn := e.finishedTurn("w1", db.NewULID(), c.status, c.reply, true, 40*time.Minute)
		e.c.OnTurnDone(e.ctx, turn, c.status)
		r := e.get(a.ID)
		if r.Status != "quota_blocked" || r.Result != nil {
			t.Fatalf("%s / %v / %s: %+v", c.status, c.reply, c.turnError, r)
		}
	}
}

func TestATurnErrorThatCannotBeCopiedHoldsTheSettle(t *testing.T) {
	e := newEnv(t, "CREATE TABLE te_fault (id INTEGER PRIMARY KEY); CREATE TRIGGER lost_turn_error BEFORE UPDATE OF turn_error ON supervisor_assignments WHEN EXISTS (SELECT 1 FROM te_fault) BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END;")
	e.runOf("w1", "API Error: Connection lost mid-response.")
	a, turn := e.finishedTurn("w1", db.NewULID(), "failed", nil, true, 40*time.Minute)
	e.exec("INSERT INTO te_fault (id) VALUES (1)")
	e.c.OnTurnDone(e.ctx, turn, "failed")
	if e.get(a.ID).Status != "delivered" {
		t.Fatal("原因抄不進去：不結案")
	}
	e.exec("DELETE FROM te_fault")
	e.c.Reconcile(e.ctx)
	r := e.get(a.ID)
	if r.Status != "awaiting_review" || r.TurnError == nil || *r.TurnError != "API Error: Connection lost mid-response." {
		t.Fatalf("%+v", r)
	}
}

func TestALimitCheckThatCannotReadTheQuotaHoldsACutTurnButNotAnAnsweredOne(t *testing.T) {
	e := newEnv(t, "")
	e.runOf("w1", "")
	cut, cutTurn := e.finishedTurn("w1", db.NewULID(), "failed", nil, true, 40*time.Minute)
	answered, ansTurn := e.finishedTurn("w1", db.NewULID(), "completed", sp("改好了，測試也過了。"), true, 40*time.Minute)
	e.quota.hitErr["w1"] = errBoom
	e.c.OnTurnDone(e.ctx, cutTurn, "failed")
	e.c.OnTurnDone(e.ctx, ansTurn, "completed")
	if e.get(cut.ID).Status != "delivered" || e.get(answered.ID).Status != "awaiting_review" {
		t.Fatal("讀不到：不當成沒撞限；答完的不必查")
	}
	delete(e.quota.hitErr, "w1")
	e.accountHit()
	e.c.Reconcile(e.ctx)
	if e.get(cut.ID).Status != "quota_blocked" {
		t.Fatal("parked once readable")
	}
}

func TestANewerTurnsErrorIsNotThisTurns(t *testing.T) {
	e := newEnv(t, "")
	e.runOf("w1", "")
	a, _ := e.finishedTurn("w1", db.NewULID(), "failed", nil, true, 40*time.Minute)
	e.exec("INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('t-next','c-w1','run-w1','web','in_flight','ok',?)", db.Now())
	e.exec("UPDATE runs SET turn_error=? WHERE id='run-w1'", sessionBanner)
	read := func(turn string) *string {
		var got *string
		if err := e.s.Read(func(q db.CoreConn) error {
			var err error
			got, err = turnErrorOf(e.ctx, q, turn)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if read(*a.TurnID) != nil {
		t.Error("a newer turn's error")
	}
	if g := read("t-next"); g == nil || *g != sessionBanner {
		t.Error("its own")
	}
	e.exec("UPDATE turns SET status='queued' WHERE id='t-next'")
	if g := read(*a.TurnID); g == nil || *g != sessionBanner {
		t.Error("a queued turn has not started")
	}
}
