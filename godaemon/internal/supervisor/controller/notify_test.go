package controller

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

func (e *env) push(key, kind string, botID *string, payload map[string]any) string {
	e.t.Helper()
	id, _, err := supervisorinbox.PushInbox(e.ctx, e.s, key, kind, nil, botID, nil, payload)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) classify() {
	e.t.Helper()
	if _, err := health.Classify(e.ctx, e.s); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) markDelivered(id string, role store.Role, turn string) {
	e.t.Helper()
	if _, err := store.MarkRoleDelivered(e.ctx, e.s, []string{id}, role, turn, "ok"); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) seedGiveUpCandidate(bot string) string {
	e.t.Helper()
	e.configureResponder()
	id := e.push("bot_request:"+bot+":x", "bot_request", sp(bot), map[string]any{"to_role": "responder", "wake": true, "from_bot_id": bot, "from_name": "fixer", "text": "請核准重建"})
	e.classify()
	e.runTurn("resp", "r-n", "c-n", "t-n", "completed", "idle")
	e.markDelivered(id, store.RoleResponder, "t-n")
	e.exec("UPDATE supervisor_inbox SET notify_attempts=5, delivered_at='2020-01-01T00:00:00Z' WHERE id=?", id)
	return id
}

func TestGivingUpOnANotificationWakesTheOtherRole(t *testing.T) {
	e := newEnv(t, "")
	id := e.seedGiveUpCandidate("w1")

	e.c.RecoverUnacked(e.ctx)

	if e.str("SELECT state FROM supervisor_inbox WHERE id=?", id) != "gave_up" {
		t.Fatal("不再補送")
	}
	if !strings.Contains(e.str("SELECT notify_error FROM supervisor_inbox WHERE id=?", id), "never acknowledged") {
		t.Error("最後一次的原因留著")
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE state NOT IN ('handled')") != 2 {
		t.Error("放棄的那則加上喊人的那則")
	}
	out, err := store.AckRole(e.ctx, e.s, id, store.RoleResponder, true)
	if err != nil || out.Kind != store.AckAcked {
		t.Fatalf("角色照樣 ack 得掉: %+v %v", out, err)
	}
	e.classify()
	due, err := store.PatrolDueFor(e.ctx, e.s, store.RolePatrol, true, "2999-01-01T00:00:00Z", 5)
	if err != nil {
		t.Fatal(err)
	}
	var told *store.InboxRow
	for i := range due {
		if due[i].Kind == "inbox_gave_up" {
			told = &due[i]
		}
	}
	if told == nil || told.Wake == nil || *told.Wake != 1 {
		t.Fatalf("另一個角色要被叫醒: %+v", due)
	}
	p := payloadObject(told.PayloadJSON)
	if jsonText(t, p["deliveries"]) != "5" {
		t.Errorf("deliveries %v", p["deliveries"])
	}
	if p["owner_role"] != "responder" || p["waiting_for"] != "fixer" || !strings.Contains(p["why"].(string), "5 次") {
		t.Errorf("payload %v", p)
	}
	e.c.RecoverUnacked(e.ctx)
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='inbox_gave_up'") != 1 {
		t.Error("只喊一次")
	}
}

func TestAFailedPatrolNotifyTurnIsNeverCountedAgainstTheResponder(t *testing.T) {
	e := newEnv(t, "")
	e.configureResponder()
	id := e.push("approval_requested:a1", "approval_requested", nil, map[string]any{})
	e.classify()
	if e.str("SELECT role FROM supervisor_inbox WHERE id=?", id) != "responder" {
		t.Fatal("路由表說這是協調者的")
	}
	for i := 0; i < policy.NotifyStallLimit; i++ {
		turn := "t-fail-" + string(rune('0'+i))
		e.runTurn("patrol", "r-p", "c-p", turn, "failed", "idle")
		e.markDelivered(id, store.RolePatrol, turn)
		e.c.RecoverUnacked(e.ctx)
		if e.str("SELECT state FROM supervisor_inbox WHERE id=?", id) != "pending" {
			t.Fatal("回合沒跑完就放回佇列，下一輪再送")
		}
	}
	patrol, ok := e.faults.Snapshot("patrol")
	if !ok || len(patrol.FailedTurns) != policy.NotifyStallLimit {
		t.Fatalf("三個不同的壞回合都是巡檢的: %+v", patrol)
	}
	if r, ok := e.faults.Snapshot("responder"); ok && len(r.FailedTurns) > 0 {
		t.Error("協調者一次都沒送過這一則，不能算它不可用")
	}
}

func TestAnAckedCompletedNotifyTurnClearsNotifyStalled(t *testing.T) {
	e := newEnv(t, "")
	e.configureResponder()
	failed := map[string]struct{}{}
	for i := 0; i < policy.NotifyStallLimit; i++ {
		turn := "t-fail-" + string(rune('0'+i))
		e.runTurn("resp", "r-r", "c-r", turn, "failed", "idle")
		failed[turn] = struct{}{}
	}
	e.faults.NoteNotifyRound("responder", failed, false)
	id := e.push("approval_requested:a684", "approval_requested", nil, map[string]any{})
	e.classify()
	e.runTurn("resp", "r-r", "c-r", "t-ok", "in_flight", "idle")
	e.markDelivered(id, store.RoleResponder, "t-ok")
	if out, err := store.AckRole(e.ctx, e.s, id, store.RoleResponder, true); err != nil || out.Kind != store.AckAcked {
		t.Fatal("the responder acks during the turn")
	}
	e.exec("UPDATE turns SET status='completed', completed_at=? WHERE id='t-ok'", isoAt(e.c.now()))

	e.c.RecoverUnacked(e.ctx)
	if f, ok := e.faults.Snapshot("responder"); !ok || len(f.FailedTurns) != 0 {
		t.Fatalf("the completed acknowledged turn is proof that notifications work again: %+v", f)
	}
}

func TestGivingUpAndWakingTheOtherRoleLandTogether(t *testing.T) {
	e := newEnv(t, "CREATE TABLE gave_up_fault (id INTEGER PRIMARY KEY); CREATE TRIGGER no_gave_up_event BEFORE INSERT ON supervisor_inbox WHEN NEW.kind='inbox_gave_up' AND EXISTS (SELECT 1 FROM gave_up_fault) BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END;")
	id := e.seedGiveUpCandidate("w2")
	e.exec("INSERT INTO gave_up_fault (id) VALUES (1)")
	e.c.RecoverUnacked(e.ctx)
	if e.str("SELECT state FROM supervisor_inbox WHERE id=?", id) != "delivered" {
		t.Fatal("喊人的事件寫不進去：不轉 gave_up，下一輪再判")
	}
	e.exec("DELETE FROM gave_up_fault")
	e.c.RecoverUnacked(e.ctx)
	if e.str("SELECT state FROM supervisor_inbox WHERE id=?", id) != "gave_up" || e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='inbox_gave_up'") != 1 {
		t.Fatal("gave_up 與喊人的事件一起落地")
	}
}

func TestAnInFlightNotifyTurnIsLeftDelivered(t *testing.T) {
	e := newEnv(t, "")
	e.configureResponder()
	id := e.push("approval_requested:a-unreadable", "approval_requested", nil, map[string]any{})
	e.classify()
	e.runTurn("resp", "r-u", "c-u", "t-u", "in_flight", "working")
	e.markDelivered(id, store.RoleResponder, "t-u")
	e.c.RecoverUnacked(e.ctx)
	if e.str("SELECT state FROM supervisor_inbox WHERE id=?", id) != "delivered" {
		t.Fatal("還在跑的回合不重送")
	}
}

func TestRecordOnlyEventsNeverOpenATurn(t *testing.T) {
	e := newEnv(t, "")
	e.runTurn("patrol", "r-p", "c-p", "t-old", "completed", "idle")
	e.push("incident:I1:resolved", "incident_resolved", nil, map[string]any{})
	e.push("health:ok", "health_changed", nil, map[string]any{"manager_health": map[string]any{"status": "healthy"}})
	e.push("qb:a1:0", "assignment_quota_blocked", nil, map[string]any{"needs_review": false})
	e.classify()

	e.c.Notify(e.ctx)

	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE state!='pending'") != 0 {
		t.Error("all stay pending")
	}
	if len(e.turns.relayed) != 0 {
		t.Error("沒有任何回合被開起來")
	}
	if e.str("SELECT last_notify_at FROM supervisors") != "<null>" {
		t.Error("喚醒視窗沒有被用掉")
	}
	if r, err := store.GetRole(e.ctx, e.s, store.RolePatrol); err != nil || r.Wakes != 0 {
		t.Error("wakes")
	}
}

func TestOneRealEventCarriesTheQuietOnesAndAStoppedPatrolKeepsThemAll(t *testing.T) {
	e := newEnv(t, "")
	e.push("incident:I1:resolved", "incident_resolved", nil, map[string]any{})
	e.push("incident:I2:opened", "incident_opened", nil, map[string]any{})
	e.classify()
	due, err := store.PatrolDueFor(e.ctx, e.s, store.RolePatrol, false, isoAt(e.c.now()), 5)
	if err != nil || len(due) != 2 {
		t.Fatalf("只記錄的那筆跟著一起送: %v %v", due, err)
	}

	e.c.Notify(e.ctx)

	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE state!='pending' OR notify_attempts!=0") != 0 || len(e.turns.relayed) != 0 {
		t.Error("a stopped patrol keeps them all")
	}
	if e.str("SELECT last_notify_at FROM supervisors") != "<null>" {
		t.Error("last_notify_at")
	}
}

func TestAnIdlePatrolGetsOneDigestAndTheBatchIsMarkedDelivered(t *testing.T) {
	e := newEnv(t, "")
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-p','patrol','running','idle',?)", isoAt(e.c.now()))
	e.push("incident:I1:resolved", "incident_resolved", nil, map[string]any{})
	e.push("incident:I2:opened", "incident_opened", nil, map[string]any{})
	e.classify()

	e.c.Notify(e.ctx)

	if len(e.turns.relayed) != 1 {
		t.Fatalf("one digest: %d", len(e.turns.relayed))
	}
	call := e.turns.relayed[0]
	if call.Bot != "patrol" || call.From == nil || *call.From != "daemon" || !strings.HasPrefix(call.CRID, "agm-inbox-") {
		t.Errorf("call %+v", call)
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE state='delivered' AND notify_turn_id='notify-turn'") != 2 {
		t.Error("both delivered and bound to the turn")
	}
	if e.str("SELECT last_notify_at FROM supervisors") == "<null>" || e.num("SELECT wakes FROM supervisor_roles WHERE role='patrol'") != 1 {
		t.Error("the wake is recorded")
	}
	if !strings.Contains(e.str("SELECT last_wake_reason FROM supervisor_roles WHERE role='patrol'"), "incident_opened") {
		t.Error("wake reason")
	}
}

func TestADigestWhoseDeliveryWriteWasLostIsBoundToItsTurnNotSentAgain(t *testing.T) {
	e := newEnv(t, "")
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-p','patrol','running','idle',?)", isoAt(e.c.now()))
	e.push("incident:I9:opened", "incident_opened", nil, map[string]any{})
	e.classify()
	e.turns.notifyOut = func(promptCall) (ports.PromptOut, error) {
		return ports.PromptOut{}, &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{"error": "delivery_state_uncommitted", "turn_id": "t-sent", "message_id": "m1", "delivery": "delivered"}}
	}

	e.c.Notify(e.ctx)

	row := "SELECT %s FROM supervisor_inbox WHERE event_key='incident:I9:opened'"
	if e.str(fmt.Sprintf(row, "state")) != "delivered" || e.str(fmt.Sprintf(row, "notify_delivery")) != "unknown" || e.num(fmt.Sprintf(row, "notify_attempts")) != 1 {
		t.Error("綁在送出去的那一筆上")
	}
	if e.str(fmt.Sprintf(row, "notify_turn_id")) != "t-sent" || len(e.turns.relayed) != 1 {
		t.Error("只送一份")
	}
}

func TestAFailedNotifyKeepsTheEventsPendingAndBacksOff(t *testing.T) {
	e := newEnv(t, "")
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-p','patrol','running','idle',?)", isoAt(e.c.now()))
	e.push("incident:I9:opened", "incident_opened", nil, map[string]any{})
	e.classify()
	e.turns.notifyOut = func(promptCall) (ports.PromptOut, error) {
		return ports.PromptOut{TurnID: "t-x", Delivery: "failed"}, nil
	}
	e.c.Notify(e.ctx)
	if e.str("SELECT state FROM supervisor_inbox") != "pending" || e.num("SELECT notify_attempts FROM supervisor_inbox") != 1 || e.str("SELECT notify_error FROM supervisor_inbox") != "delivery failed" {
		t.Error("deferred, not dropped")
	}
	if e.str("SELECT last_notify_at FROM supervisors") != "<null>" {
		t.Error("a failed notify does not use the window")
	}
}

func TestTheManagerNeverBorrowsTheDefaultAccountsReading(t *testing.T) {
	e := newEnv(t, "")
	reading := func(used float64, reset string) *quota.Quota {
		w := &quota.Window{UsedPct: used, ResetsAt: sp(reset)}
		return &quota.Quota{FiveHour: w, SevenDay: w, Fable: w}
	}
	e.quota.readings["claude"] = reading(100, "2999-01-01T00:00:00Z")
	if e.c.managerQuota(e.ctx, "cc9") != nil || e.c.QuotaResetAt(e.ctx, "cc9") != nil {
		t.Error("裸 claude 是另一個帳號")
	}
	e.quota.readings["claude:cc9"] = reading(20, "2999-02-01T00:00:00Z")
	if q := e.c.managerQuota(e.ctx, "cc9"); q == nil || q.FiveHour.UsedPct != 20 {
		t.Error("own reading")
	}
	if r := e.c.QuotaResetAt(e.ctx, "cc9"); r == nil || *r != "2999-02-01T00:00:00Z" {
		t.Error("own reset")
	}
}

func TestTheSoonestResetIsDecidedByInstantNotByString(t *testing.T) {
	e := newEnv(t, "")
	w := func(reset string) *quota.Window { return &quota.Window{UsedPct: 20, ResetsAt: sp(reset)} }
	e.quota.readings["claude:cc9"] = &quota.Quota{FiveHour: w("2999-02-01T08:00:00+08:00"), SevenDay: w("2999-02-01T00:30:00Z"), Fable: w("2999-02-01T01:00:00Z")}
	if r := e.c.QuotaResetAt(e.ctx, "cc9"); r == nil || *r != "2999-02-01T08:00:00+08:00" {
		t.Errorf("got %v", r)
	}
}

func TestWakeReasonCountsOnlyWakingEventsInFirstSeenOrder(t *testing.T) {
	zero, one := int64(0), int64(1)
	rows := []store.InboxRow{{Kind: "b", Wake: &one}, {Kind: "a"}, {Kind: "b"}, {Kind: "q", Wake: &zero}}
	if got := wakeReason(rows); got != "b×2, a" {
		t.Error(got)
	}
}

func TestTheNotifyCRIDIgnoresOrderButNotMembersOrAttempts(t *testing.T) {
	first := InboxNotifyCRID("agm-inbox-", []NotifyBatchRow{{"e1", 1}, {"e2", 0}})
	second := InboxNotifyCRID("agm-inbox-", []NotifyBatchRow{{"e2", 1}})
	if first == second {
		t.Error("different batches")
	}
	if InboxNotifyCRID("agm-inbox-", []NotifyBatchRow{{"e2", 0}, {"e1", 1}}) != first {
		t.Error("同一批重送要同一個 id")
	}
	if InboxNotifyCRID("agm-responder-inbox-", []NotifyBatchRow{{"e2", 1}}) == second {
		t.Error("prefix matters")
	}
	if got := InboxNotifyCRID("p-", nil); got != "p-e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Error(got)
	}
}

func TestThePatrolNotifiesAndMarksOnlyItsOwnEvents(t *testing.T) {
	e := newEnv(t, "")
	e.configureResponder()
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-p','patrol','running','idle',?)", isoAt(e.c.now()))
	own := e.push("incident:I1:opened", "incident_opened", nil, map[string]any{})
	other := e.push("incident:I2:opened", "incident_opened", nil, map[string]any{})
	e.classify()
	e.exec("UPDATE supervisor_inbox SET role='responder', claimed_by=NULL WHERE id=?", other)

	e.c.Notify(e.ctx)

	if len(e.turns.relayed) != 1 {
		t.Fatalf("one digest: %d", len(e.turns.relayed))
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE id='"+own+"' AND state='delivered'") != 1 {
		t.Fatal("the patrol's own event is delivered")
	}
	if e.num("SELECT COUNT(*) FROM supervisor_inbox WHERE id='"+other+"' AND state='pending' AND notify_turn_id IS NULL") != 1 {
		t.Fatal("the responder's event stays pending and unbound")
	}
}
