package responder

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type fakePrompter struct {
	out   PromptOut
	err   error
	calls []string
	crids []string
}

func (f *fakePrompter) PromptRelayed(_ context.Context, botID, text, crid, sender string) (PromptOut, error) {
	f.calls = append(f.calls, text)
	f.crids = append(f.crids, crid)
	return f.out, f.err
}

type fakeLogin struct{ screen *bool }

func (f *fakeLogin) PaneShowsLoginProblem(context.Context, db.Run) *bool { return f.screen }

func bp(b bool) *bool { return &b }

func notifyEnv(t *testing.T) (*testEnv, *fakePrompter, *fakeLogin) {
	t.Helper()
	e := newEnv(t)
	p := &fakePrompter{out: PromptOut{TurnID: "t-n", Delivery: "ok"}}
	l := &fakeLogin{screen: bp(false)}
	e.d.Prompter = p
	e.d.Login = l
	e.d.Config = func() NotifyConfig { return NotifyConfig{BatchSecs: 20, MaxBackoffSecs: 600} }
	return e, p, l
}

func (e *testEnv) notify(t *testing.T) {
	t.Helper()
	if err := Notify(e.ctx, e.d); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) request(t *testing.T, key string) string {
	t.Helper()
	id := pushEvent(t, e.ctx, e.s, key, "approval_requested", map[string]any{})
	if _, err := health.Classify(e.ctx, e.s); err != nil {
		t.Fatal(err)
	}
	exec(t, e.ctx, e.s, "UPDATE supervisor_inbox SET created_at='2026-01-01T00:00:00Z'")
	return id
}

func (e *testEnv) idleRun(t *testing.T) {
	t.Helper()
	exec(t, e.ctx, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('run-r','resp','running','idle',?)", db.Now())
}

func ago(secs int) string {
	return time.Now().Add(-time.Duration(secs) * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
}

func TestNotifyRefusesAMissingDependency(t *testing.T) {
	e, _, _ := notifyEnv(t)
	for i, broken := range []func(*Deps){
		func(d *Deps) { d.Prompter = nil },
		func(d *Deps) { var p *fakePrompter; d.Prompter = p },
		func(d *Deps) { d.Login = nil },
		func(d *Deps) { d.Config = nil },
		func(d *Deps) { d.Quota = nil },
	} {
		d := e.d
		broken(&d)
		if err := Notify(e.ctx, d); !errors.Is(err, ErrUnwired) {
			t.Fatalf("#%d: %v", i, err)
		}
	}
}

func TestABotRequestDigestQuotesTheSenderAndSaysItIsData(t *testing.T) {
	ev := store.InboxRow{ID: "e1", EventKey: "k", BotID: sp("b1"), Kind: "bot_request", State: "pending", Wake: func() *int64 { v := int64(1); return &v }(),
		PayloadJSON: `{"from_bot_id":"b1","from_name":"fixer","text":"請核准重建 abc123","sender_verified":false}`}
	d := Digest([]store.InboxRow{ev})
	for _, want := range []string{"from=fixer（b1）", "來源未以 bot token 驗證", "請核准重建 abc123", "不能當成新的授權"} {
		if !strings.Contains(d, want) {
			t.Fatalf("缺 %q：%s", want, d)
		}
	}
	late := ev
	late.Kind = "assignment_completed"
	late.AssignmentID = sp("a1")
	late.PayloadJSON = `{"result":"已經推上 main","late_reply":true,"assignment_status":"awaiting_review","note":"hook 晚到"}`
	d = Digest([]store.InboxRow{late})
	for _, want := range []string{"回覆晚到", "awaiting_review", "已經推上 main"} {
		if !strings.Contains(d, want) {
			t.Fatalf("缺 %q：%s", want, d)
		}
	}
	stuck := late
	stuck.Kind = "assignment_undeliverable"
	stuck.PayloadJSON = `{"assignment_id":"a1","reason":"排進佇列等了 31 分鐘，對方一直沒有回合結束的空檔","status":"blocked","hint":"等那顆 bot 空下來再派一次（followup），或改派給別人。"}`
	d = Digest([]store.InboxRow{stuck})
	if !strings.Contains(d, "排進佇列等了 31 分鐘") || !strings.Contains(d, "followup") || strings.Contains(d, "節錄：（空）") {
		t.Fatalf("stuck：%s", d)
	}
	quiet := ev
	quiet.Wake = func() *int64 { v := int64(0); return &v }()
	if d := Digest([]store.InboxRow{quiet}); !strings.Contains(d, "event_id=e1 kind=bot_request（只記錄，不需回覆）") {
		t.Fatalf("quiet：%s", d)
	}
}

func TestALaterBatchThatSharesTheLastIDAndMaxAttemptsGetsItsOwnCrid(t *testing.T) {
	row := func(id string, n int64) store.InboxRow { return store.InboxRow{ID: id, NotifyAttempts: n} }
	first := InboxNotifyCrid("agm-responder-inbox-", []store.InboxRow{row("e1", 1), row("e2", 0)})
	second := InboxNotifyCrid("agm-responder-inbox-", []store.InboxRow{row("e2", 1)})
	if first == second {
		t.Fatal("撞號會讓下一批吃到 409 text_mismatch")
	}
	if InboxNotifyCrid("agm-responder-inbox-", []store.InboxRow{row("e2", 0), row("e1", 1)}) != first {
		t.Fatal("同一批重送要同一個 id")
	}
	if first != "agm-responder-inbox-8deb25fbadf9169a32e0fe1b950d9a53b2ab66285d137fcb62c59084c48f98bd" ||
		second != "agm-responder-inbox-416588af8444d5c2b8c73df2f35f849d344cf2cc5ef2fc0086439980d1405557" {
		t.Fatalf("與 Rust sha256(id‖0xff‖attempts LE) 位元組不一致：%s %s", first, second)
	}
}

func TestAnOutOfQuotaResponderKeepsItsRequestsAndPatrolNeverGetsThem(t *testing.T) {
	e, p, _ := notifyEnv(t)
	e.request(t, "approval:A1:requested")
	e.idleRun(t)
	e.q.readings["claude:cc0"] = blocked()
	e.notify(t)
	r := e.row(t)
	if r.Status != "waiting_quota" || r.Wakes != 0 || r.NotifyNextAt == nil {
		t.Fatalf("等額度：%+v", r)
	}
	if n := scalar(t, e.ctx, e.s, "SELECT COUNT(*) FROM supervisor_inbox WHERE state='pending' AND notify_attempts=0"); n != 1 {
		t.Fatalf("等額度不算送失敗，也不燒重試次數：%d", n)
	}
	if due, _ := store.PatrolDueFor(e.ctx, e.s, store.RolePatrol, true, farFuture, 5); len(due) != 0 {
		t.Fatalf("不倒回巡檢：%d", len(due))
	}
	if len(p.calls) != 0 {
		t.Fatalf("不送：%d", len(p.calls))
	}
}

func TestAStoredResetInTheOldSpellingOfTheSameInstantIsNotRewritten(t *testing.T) {
	e, _, _ := notifyEnv(t)
	e.request(t, "approval:A1:requested")
	e.idleRun(t)
	q := blocked()
	q.LimitHit.Until = sp("2999-01-01T05:00:00.000Z")
	e.q.readings["claude:cc0"] = q
	e.notify(t)
	legacy := "2999-01-01T05:00:00Z"
	exec(t, e.ctx, e.s, "UPDATE supervisor_roles SET quota_reset_at=? WHERE role='responder'", legacy)
	e.notify(t)
	if r := e.row(t); r.Status != "waiting_quota" || r.QuotaResetAt == nil || *r.QuotaResetAt != legacy {
		t.Fatalf("同一個時刻，不重寫：%+v", r)
	}
}

func TestAnotherAccountsQuotaIsNotThisRespondersQuota(t *testing.T) {
	e, _, _ := notifyEnv(t)
	exec(t, e.ctx, e.s, "UPDATE bots SET identity='cc1' WHERE id='resp'")
	e.request(t, "approval:A1:requested")
	e.idleRun(t)
	e.q.readings["claude"] = blocked()
	e.notify(t)
	if e.row(t).Status == "waiting_quota" {
		t.Fatal("別人的額度不是自己的")
	}
	e.q.readings["claude:cc1"] = blocked()
	e.notify(t)
	if e.row(t).Status != "waiting_quota" {
		t.Fatal("自己的撞限要等")
	}
}

func TestAFableHitDoesNotParkAResponderRunningOpusInNotify(t *testing.T) {
	e, _, _ := notifyEnv(t)
	exec(t, e.ctx, e.s, "UPDATE bots SET model='opus' WHERE id='resp'")
	e.request(t, "approval:A1:requested")
	e.idleRun(t)
	q := available()
	q.LimitHit = blocked().LimitHit
	q.LimitHit.Bucket = sp("fable")
	e.q.readings["claude:cc0"] = q
	e.notify(t)
	if e.row(t).Status == "waiting_quota" {
		t.Fatal("Fable 桶不管跑 opus 的協調者")
	}
}

func TestANotLoggedInResponderIsFlaggedAndClearedWhenTheScreenRecovers(t *testing.T) {
	e, p, l := notifyEnv(t)
	e.idleRun(t)
	bot := e.bot(t)
	e.d.noteLoginProblem(e.ctx, bot, "")
	if e.row(t).Status != "" {
		t.Fatal("畫面正常不標")
	}
	l.screen = bp(true)
	e.d.noteLoginProblem(e.ctx, bot, "")
	r := e.row(t)
	if r.Status != "needs_login" || r.WaitingSince == nil || !strings.Contains(deref(r.StatusDetail), "/login") {
		t.Fatalf("要標 needs_login：%+v", r)
	}
	out, err := StatusJSON(e.ctx, e.d)
	if err != nil || out["status"] != "needs_login" || out["unavailable_reason"] != health.ReasonNeedsLogin {
		t.Fatalf("status：%v %v", out, err)
	}
	e.notify(t)
	if e.row(t).Status != "needs_login" {
		t.Fatal("畫面還要登入就不解除")
	}
	l.screen = nil
	e.notify(t)
	if e.row(t).Status != "needs_login" {
		t.Fatal("讀不到畫面不是恢復")
	}
	l.screen = bp(false)
	e.notify(t)
	r = e.row(t)
	if r.Status != "" || deref(r.StatusDetail) != "登入已恢復" || r.WaitingSince != nil {
		t.Fatalf("畫面恢復就解除：%+v", r)
	}
	l.screen = bp(true)
	p.err = errors.New("composer_unreadable")
	e.request(t, "approval:A1:requested")
	e.notify(t)
	if e.row(t).Status != "needs_login" {
		t.Fatal("送不出去時看畫面，要登入就標")
	}
	if n := scalar(t, e.ctx, e.s, "SELECT notify_attempts FROM supervisor_inbox"); n != 1 {
		t.Fatalf("送失敗要退避並記一次：%d", n)
	}
}

func TestADeliveredNotifyIsNotAQuotaRecoveryUntilTheResponderAnswers(t *testing.T) {
	e, _, _ := notifyEnv(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.SetRoleStatus(e.ctx, e.s, store.RoleResponder, "waiting_quota", sp("撞限"), nil))
	exec(t, e.ctx, e.s, "UPDATE supervisor_roles SET waiting_since='2026-09-14T00:00:00Z' WHERE role='responder'")
	now := db.Now()
	exec(t, e.ctx, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('run-r','resp','running','working',?)", now)
	exec(t, e.ctx, e.s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('c-r','resp',?)", now)
	for _, c := range [][2]string{{"ok", "t-ok"}, {"unknown", "t-unknown"}} {
		exec(t, e.ctx, e.s, "UPDATE turns SET status='queued' WHERE run_id='run-r' AND status='in_flight'")
		exec(t, e.ctx, e.s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at) VALUES (?,'c-r','run-r','web','in_flight',?)", c[1], now)
		id := pushEvent(t, e.ctx, e.s, "k-"+c[1], "approval_requested", map[string]any{})
		if _, err := health.Classify(e.ctx, e.s); err != nil {
			t.Fatal(err)
		}
		if _, err := store.MarkRoleDelivered(e.ctx, e.s, []string{id}, store.RoleResponder, c[1], c[0]); err != nil {
			t.Fatal(err)
		}
		e.notify(t)
		if e.row(t).Status != "waiting_quota" {
			t.Fatalf("delivery=%s 但還沒有回答，不算恢復", c[0])
		}
	}
	exec(t, e.ctx, e.s, "UPDATE turns SET status='completed', completed_at=? WHERE id='t-unknown'", ago(60))
	exec(t, e.ctx, e.s, "UPDATE runs SET turn_error='You''ve hit your usage limit' WHERE id='run-r'")
	e.notify(t)
	if e.row(t).Status != "waiting_quota" {
		t.Fatal("撞限收場的回合不是答得動")
	}
	exec(t, e.ctx, e.s, "UPDATE runs SET turn_error=NULL WHERE id='run-r'")
	e.notify(t)
	r := e.row(t)
	if r.Status != "" || deref(r.StatusDetail) != "額度已恢復（協調者完成了一個回合）" || r.WaitingSince != nil {
		t.Fatalf("答完才算恢復：%+v", r)
	}
}

func TestATurnThatJustEndedIsNotYetProofAndANotedErrorNeverIs(t *testing.T) {
	e := newEnv(t)
	now := db.Now()
	e.idleRun(t)
	exec(t, e.ctx, e.s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('c-r','resp',?)", now)
	exec(t, e.ctx, e.s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at,completed_at) VALUES ('t1','c-r','run-r','web','completed',?,?)", ago(120), ago(1))
	if AnsweredSince(e.ctx, e.s, "resp", nil) {
		t.Fatal("回合剛結束的那幾秒不能當證據")
	}
	exec(t, e.ctx, e.s, "UPDATE turns SET completed_at=? WHERE id='t1'", ago(60))
	if !AnsweredSince(e.ctx, e.s, "resp", nil) {
		t.Fatal("過了擷取等待就是證據")
	}
	exec(t, e.ctx, e.s, "INSERT INTO messages (id,conversation_id,turn_id,role,content,source,incomplete,created_at) VALUES ('m1','c-r','t1','system','You''ve hit your session limit','system',1,?)", now)
	if AnsweredSince(e.ctx, e.s, "resp", nil) {
		t.Fatal("撞限收場的回合不是答得動")
	}
	exec(t, e.ctx, e.s, "DELETE FROM messages WHERE id='m1'")
	exec(t, e.ctx, e.s, "UPDATE runs SET turn_error='You''ve hit your session limit' WHERE id='run-r'")
	if AnsweredSince(e.ctx, e.s, "resp", nil) {
		t.Fatal("那格還是這一回合的")
	}
	exec(t, e.ctx, e.s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at) VALUES ('t2','c-r','run-r','web','in_flight',?)", db.Now())
	if !AnsweredSince(e.ctx, e.s, "resp", nil) {
		t.Fatal("更晚開始的回合才是那格的主人")
	}
	if AnsweredSince(e.ctx, e.s, "resp", sp("2999-01-01T00:00:00Z")) {
		t.Fatal("等待開始之前的回合不算")
	}
}

func TestAnEmptyQueueClearsTheWaitOnlyWithARealReading(t *testing.T) {
	e, _, _ := notifyEnv(t)
	if err := store.SetRoleStatus(e.ctx, e.s, store.RoleResponder, "waiting_quota", sp("撞限"), sp(farFuture)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRoleNotifyNext(e.ctx, e.s, store.RoleResponder, sp(farFuture)); err != nil {
		t.Fatal(err)
	}
	e.notify(t)
	if r := e.row(t); r.Status != "waiting_quota" || deref(r.NotifyNextAt) != farFuture {
		t.Fatalf("查不到額度不等於額度回來了：%+v", r)
	}
	e.q.readings["claude:cc0"] = available()
	e.notify(t)
	if r := e.row(t); r.Status != "" || r.NotifyNextAt != nil || deref(r.StatusDetail) != "額度已恢復" {
		t.Fatalf("有讀數才恢復：%+v", r)
	}
}

func TestABlockedResponderDoesNotPushItsRetryTimeEveryTick(t *testing.T) {
	e, _, _ := notifyEnv(t)
	e.request(t, "approval:A1:requested")
	e.q.readings["claude:cc0"] = blocked()
	e.notify(t)
	first := e.row(t)
	if first.Status != "waiting_quota" || first.NotifyNextAt == nil {
		t.Fatalf("排了下一次重試：%+v", first)
	}
	events := len(e.events)
	e.notify(t)
	e.notify(t)
	later := e.row(t)
	if deref(later.NotifyNextAt) != *first.NotifyNextAt || later.UpdatedAt != first.UpdatedAt || len(e.events) != events {
		t.Fatalf("沒有新讀數就不推移重試時間：%v→%v，事件 %d→%d", *first.NotifyNextAt, deref(later.NotifyNextAt), events, len(e.events))
	}
}

func TestAStoppedResponderLeavesEverythingPending(t *testing.T) {
	e, p, _ := notifyEnv(t)
	e.request(t, "approval:A1:requested")
	e.notify(t)
	due, err := store.PatrolDueFor(e.ctx, e.s, store.RoleResponder, true, farFuture, 0)
	if err != nil || len(due) != 1 || due[0].State != "pending" || e.row(t).Wakes != 0 || len(p.calls) != 0 {
		t.Fatalf("停著就什麼都不送：%v %d wakes=%d calls=%d", err, len(due), e.row(t).Wakes, len(p.calls))
	}
}

func TestADueBatchIsDeliveredOnceAndRecordedAsAWake(t *testing.T) {
	e, p, _ := notifyEnv(t)
	a := e.request(t, "approval:A1:requested")
	b := e.request(t, "approval:A2:requested")
	e.idleRun(t)
	e.notify(t)
	if len(p.calls) != 1 || !strings.Contains(p.calls[0], "event_id="+a) || !strings.Contains(p.calls[0], "event_id="+b) {
		t.Fatalf("一批一次：%v", p.calls)
	}
	if !strings.HasPrefix(p.crids[0], "agm-responder-inbox-") {
		t.Fatalf("crid：%s", p.crids[0])
	}
	r := e.row(t)
	if r.Wakes != 1 || r.EventsDelivered != 2 || deref(r.LastWakeReason) != "approval_requested×2" {
		t.Fatalf("wake：%+v", r)
	}
	if n := scalar(t, e.ctx, e.s, "SELECT COUNT(*) FROM supervisor_inbox WHERE state='delivered' AND notify_turn_id='t-n'"); n != 2 {
		t.Fatalf("標成已送：%d", n)
	}
	e.notify(t)
	if len(p.calls) != 1 {
		t.Fatal("送過的不再送")
	}
}

func TestAnUncommittedDeliveryCountsAsUnknownNotAFailure(t *testing.T) {
	e, p, _ := notifyEnv(t)
	e.request(t, "approval:A1:requested")
	e.idleRun(t)
	p.err = &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{"error": uncommittedDelivery, "turn_id": "t-u", "delivery": "unknown"}}
	e.notify(t)
	if n := scalar(t, e.ctx, e.s, "SELECT COUNT(*) FROM supervisor_inbox WHERE state='delivered' AND notify_turn_id='t-u' AND notify_delivery='unknown'"); n != 1 {
		t.Fatalf("欠送要記成 unknown 已送：%d", n)
	}
	e.request(t, "approval:A2:requested")
	p.err = &ports.LcError{Kind: ports.LcUncommitted, Body: map[string]any{"error": uncommittedDelivery, "turn_id": "t-f", "delivery": "failed"}}
	exec(t, e.ctx, e.s, "UPDATE supervisor_roles SET last_notify_at=NULL")
	e.notify(t)
	if n := scalar(t, e.ctx, e.s, "SELECT notify_attempts FROM supervisor_inbox WHERE event_key='approval:A2:requested'"); n != 1 {
		t.Fatalf("欠送且確定失敗要退避：%d", n)
	}
}

func TestTheResponderGaveUpEventKeyKindAndPayloadSnapshot(t *testing.T) {
	e := newEnv(t)
	health.ReportGaveUp(e.ctx, e.s, e.d.runtime(), health.GaveUpResponder, "boom")
	at := deref(e.row(t).WatchdogGaveUpAt)
	var key, kind, payload string
	if err := e.s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(e.ctx, "SELECT event_key, kind, payload_json FROM supervisor_inbox WHERE kind='responder_watchdog_gave_up'")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&key, &kind, &payload)
	}); err != nil {
		t.Fatal(err)
	}
	if key != "responder_watchdog:gave_up:"+at || kind != "responder_watchdog_gave_up" {
		t.Fatalf("key/kind：%s %s", key, kind)
	}
	var got map[string]any
	if err := serdejson.UnmarshalString(payload, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"why": "boom", "gave_up_at": at, "action": "`bin/agm responder-start`；bot 申請留在 inbox，等超過 5 分鐘的核准會改派給巡檢裁示"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload：%v", got)
	}
}

func TestTheResponderNotifiesAndMarksOnlyItsOwnEvents(t *testing.T) {
	e, p, _ := notifyEnv(t)
	own := e.request(t, "approval:A1:requested")
	patrol := e.request(t, "approval:A2:requested")
	exec(t, e.ctx, e.s, "UPDATE supervisor_inbox SET role='patrol', claimed_by=NULL WHERE id=?", patrol)
	e.idleRun(t)
	e.notify(t)
	if len(p.calls) != 1 || !strings.Contains(p.calls[0], "event_id="+own) || strings.Contains(p.calls[0], "event_id="+patrol) {
		t.Fatalf("only the responder's own event is sent: %v", p.calls)
	}
	if n := scalar(t, e.ctx, e.s, "SELECT COUNT(*) FROM supervisor_inbox WHERE id=? AND state='pending' AND notify_turn_id IS NULL", patrol); n != 1 {
		t.Fatal("the patrol's event stays pending and unbound")
	}
}
