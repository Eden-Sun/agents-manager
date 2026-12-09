package responder

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const farFuture = "2999-01-01T00:00:00Z"

func roleP(r store.Role) *store.Role { return &r }

func pushEvent(t *testing.T, ctx context.Context, s *db.CoreStore, key, kind string, payload map[string]any) string {
	t.Helper()
	id, inserted, err := supervisorinbox.PushInbox(ctx, s, key, kind, nil, nil, nil, payload)
	if err != nil || !inserted {
		t.Fatalf("push %s: inserted=%v err=%v", key, inserted, err)
	}
	return id
}

func turnFor(t *testing.T, ctx context.Context, s *db.CoreStore, bot, run, conv, turn string) {
	t.Helper()
	now := db.Now()
	exec(t, ctx, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,'running','working',?)", run, bot, now)
	exec(t, ctx, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES (?,?,?)", conv, bot, now)
	exec(t, ctx, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at) VALUES (?,?,?,'web','in_flight',?)", turn, conv, run, now)
}

func TestTheInboxFilterHappensBeforeTheLimit(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	for i := 0; i < 220; i++ {
		pushEvent(t, ctx, s, "incident:I"+db.NewULID(), "incident_opened", map[string]any{})
	}
	mine := pushEvent(t, ctx, s, "approval:A1:requested", "approval_requested", map[string]any{})
	if _, err := health.Classify(ctx, s); err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListFor(ctx, s, roleP(store.RoleResponder), false, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != mine {
		t.Fatalf("協調者的清單 = %d 筆，要只有 %s", len(listed), mine)
	}
	audit, _ := store.ListFor(ctx, s, roleP(store.RoleResponder), true, 200)
	if len(audit) != 1 {
		t.Fatalf("--all 也一樣：%d", len(audit))
	}
	patrol, _ := store.ListFor(ctx, s, roleP(store.RolePatrol), false, 200)
	if len(patrol) != 200 {
		t.Fatalf("巡檢應看滿 200 筆：%d", len(patrol))
	}
	for _, e := range patrol {
		if e.Kind != "incident_opened" {
			t.Fatalf("巡檢不該看到 %s", e.Kind)
		}
	}
	all, _ := store.ListFor(ctx, s, nil, false, 1000)
	if len(all) != 221 {
		t.Fatalf("不指定角色：%d", len(all))
	}
}

func TestAnEventAlreadyClaimedByPatrolStaysWithPatrolAfterTheSwitch(t *testing.T) {
	s, ctx := flowStore(t)
	id := pushEvent(t, ctx, s, "approval:A1:requested", "approval_requested", map[string]any{})
	if _, err := health.Classify(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n, err := store.MarkRoleDelivered(ctx, s, []string{id}, store.RolePatrol, "t-old", "ok"); err != nil || n != 1 {
		t.Fatalf("mark patrol: %d %v", n, err)
	}
	if ok, err := store.RequeueInbox(ctx, s, id, "notify turn did not complete"); err != nil || !ok {
		t.Fatalf("requeue: %v %v", ok, err)
	}
	configureResponder(t, s, ctx)

	if due, _ := store.PatrolDueFor(ctx, s, store.RoleResponder, true, farFuture, 0); len(due) != 0 {
		t.Fatal("協調者不會撿走它")
	}
	if due, _ := store.PatrolDueFor(ctx, s, store.RolePatrol, true, farFuture, 5); len(due) != 1 {
		t.Fatalf("還是巡檢的：%d", len(due))
	}
	if n, _ := store.MarkRoleDelivered(ctx, s, []string{id}, store.RoleResponder, "t-new", "ok"); n != 0 {
		t.Fatalf("協調者不能標送達：%d", n)
	}
	out, err := store.AckRole(ctx, s, id, store.RoleResponder, true)
	if err != nil || out.Kind != store.AckClaimedByOther || out.Owner != "patrol" {
		t.Fatalf("協調者結案：%v %v", out, err)
	}
	if out, err := store.AckRole(ctx, s, id, store.RolePatrol, true); err != nil || out.Kind != store.AckAcked {
		t.Fatalf("巡檢結案：%v %v", out, err)
	}
}

func TestANewRequestSentInsideANoticeTurnStillWakesTheResponder(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	out, err := Intercept(ctx, s, nil, Incoming{TargetBotID: "resp", FromBotID: "patrol", Text: "巡檢發現 builder 卡住", ClientRequestID: ptr("p-1"), Verified: true, Via: "api"})
	if err != nil || out == nil || out["routed"] != "responder" || out["wake"] != true {
		t.Fatalf("handover: %v %v", out, err)
	}

	turnFor(t, ctx, s, "w1", "run-w1", "c-w1", "t-w1")
	a, err := store.InsertAssignmentLinked(ctx, s, store.NewAssignment{TargetBotID: "w1", ClientRequest: "note-1", Text: "已核准，可以建置"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkDelivered(ctx, s, a.ID, "t-w1", "ok"); err != nil {
		t.Fatal(err)
	}

	restart, err := Intercept(ctx, s, nil, Incoming{TargetBotID: "resp", FromBotID: "w1", Text: "建置完成，請核准重啟 daemon", Verified: true, Via: "shim"})
	if err != nil || restart == nil || restart["wake"] != true {
		t.Fatalf("notice-turn 裡的新申請要叫醒：%v %v", restart, err)
	}
	ackOut, _ := Intercept(ctx, s, nil, Incoming{TargetBotID: "resp", FromBotID: "w1", Text: "收到，開始建置", Verified: true, Via: "shim", Mark: ReplyMark{Ack: true}})
	if ackOut["wake"] != false {
		t.Fatalf("ack 只記錄：%v", ackOut)
	}
	reply, _ := Intercept(ctx, s, nil, Incoming{TargetBotID: "resp", FromBotID: "w1", Text: "照 note-1 開始", Verified: true, Via: "shim", Mark: ReplyMark{ReplyTo: ptr("note-1")}})
	if reply["wake"] != false {
		t.Fatalf("明講回覆交辦只記錄：%v", reply)
	}
	bogus, _ := Intercept(ctx, s, nil, Incoming{TargetBotID: "resp", FromBotID: "w1", Text: "請核准重啟（編的 id）", Verified: true, Via: "shim", Mark: ReplyMark{ReplyTo: ptr("nope")}})
	if bogus["wake"] != true {
		t.Fatalf("編的 reply_to 要叫醒：%v", bogus)
	}

	due, err := store.PatrolDueFor(ctx, s, store.RoleResponder, true, farFuture, 0)
	if err != nil {
		t.Fatal(err)
	}
	var wake, quiet int
	for _, e := range due {
		if e.Wake != nil && *e.Wake == 1 {
			wake++
		} else if e.Wake != nil && *e.Wake == 0 {
			quiet++
		}
	}
	if wake != 3 || quiet != 2 {
		t.Fatalf("叫醒 %d 只記錄 %d，要 3 與 2", wake, quiet)
	}
}

func TestAReplyBetweenRolesIsQuietOnlyWhenItNamesWhatItAnswers(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	handover, err := Intercept(ctx, s, nil, Incoming{TargetBotID: "resp", FromBotID: "patrol", Text: "巡檢：builder 卡住三小時", ClientRequestID: ptr("p-2"), Verified: true, Via: "api"})
	if err != nil {
		t.Fatal(err)
	}
	handoverID := handover["inbox_event_id"].(string)
	turnFor(t, ctx, s, "resp", "run-r", "c-r", "t-r")
	if n, err := store.MarkRoleDelivered(ctx, s, []string{handoverID}, store.RoleResponder, "t-r", "ok"); err != nil || n != 1 {
		t.Fatalf("mark: %d %v", n, err)
	}

	unmarked, err := Intercept(ctx, s, nil, Incoming{TargetBotID: "patrol", FromBotID: "resp", Text: "builder 要動使用者的設定，請問使用者", Verified: true, Via: "api"})
	if err != nil || unmarked["routed"] != "patrol" || unmarked["wake"] != true {
		t.Fatalf("沒標記就是新的事：%v %v", unmarked, err)
	}
	reply, err := Intercept(ctx, s, nil, Incoming{TargetBotID: "patrol", FromBotID: "resp", Text: "收到，已派 builder 續作", Verified: true, Via: "api", Mark: ReplyMark{ReplyTo: &handoverID}})
	if err != nil || reply["wake"] != false {
		t.Fatalf("明講回覆只記錄：%v %v", reply, err)
	}
	due, _ := store.PatrolDueFor(ctx, s, store.RolePatrol, true, farFuture, 5)
	n := 0
	for _, e := range due {
		if e.Wake != nil && *e.Wake == 1 {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("只有沒標記的那句叫醒巡檢：%d", n)
	}
}

func TestAReplayOfACompactedRequestIsStillAReplay(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	text := "請核准重建 abc123\n" + strings.Repeat("細節 ", 8*1024)
	in := Incoming{TargetBotID: "patrol", FromBotID: "w1", Text: text, ClientRequestID: ptr("r-big"), Verified: true, Via: "api"}
	first, err := Intercept(ctx, s, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	id := first["inbox_event_id"].(string)
	if out, err := store.AckRole(ctx, s, id, store.RoleResponder, true); err != nil || out.Kind != store.AckAcked {
		t.Fatalf("ack: %v %v", out, err)
	}
	exec(t, ctx, s, "UPDATE supervisor_inbox SET updated_at=? WHERE id=?", db.IsoIn(-2*86400), id)
	n, err := store.CompactHandledPayloads(ctx, s, store.CompactHandledAfterSecs, store.CompactHandledMinBytes)
	if err != nil || n != 1 {
		t.Fatalf("前提：這一筆被壓掉了：%d %v", n, err)
	}
	again, err := Intercept(ctx, s, nil, in)
	if err != nil || again["duplicate"] != true || again["inbox_event_id"] != id {
		t.Fatalf("壓掉後的重送仍是重播：%v %v", again, err)
	}
	_, err = Intercept(ctx, s, nil, Incoming{TargetBotID: "patrol", FromBotID: "w1", Text: "完全不同的一句", ClientRequestID: ptr("r-big"), Verified: true, Via: "api"})
	var lc *ports.LcError
	if !errorsAs(err, &lc) || lc.Body["reason"] != "request_mismatch" {
		t.Fatalf("內容不同要 409：%v", err)
	}
}

func errorsAs(err error, target **ports.LcError) bool {
	lc, ok := err.(*ports.LcError)
	if ok {
		*target = lc
	}
	return ok
}
