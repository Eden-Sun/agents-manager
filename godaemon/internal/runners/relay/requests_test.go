package relay

import (
	"errors"
	"math"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type reqFx struct {
	*env
	policy   *fakePolicy
	prompter *fakePrompter
	inbox    *fakeInbox
}

func newReqFx(t *testing.T) *reqFx {
	e := newEnv(t)
	f := &reqFx{env: e, policy: &fakePolicy{deny: map[[2]string]*PolicyError{}}, prompter: &fakePrompter{store: e.store}, inbox: &fakeInbox{}}
	e.deps.Policy, e.deps.Prompter, e.deps.Inbox = f.policy, f.prompter, f.inbox
	return f
}

func at(off time.Duration) string { return iso(off) }

func (f *reqFx) turn(conv, run, status string, created, completed string) string {
	id := db.NewULID()
	var r, c any
	if run != "" {
		r = run
	}
	if completed != "" {
		c = completed
	}
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,?,'web',?,'ok',?,?)", id, conv, r, status, created, c)
	return id
}

func (f *reqFx) msg(conv, turn, role, content string) {
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,?,?,'hook',?)", db.NewULID(), conv, turn, role, content, db.Now())
}

func (f *reqFx) request(from, to, target, state string) string {
	id := db.NewULID()
	var tt any
	if target != "" {
		tt = target
	}
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES(?,?,?,?,'first request','[]',?,?,?)", id, from, to, "key-"+id, tt, state, db.Now())
	return id
}

func (f *reqFx) notices(conv string) int64 {
	return f.int64("SELECT COUNT(*) FROM turns WHERE conversation_id=? AND client_request_id LIKE 'relay-result:%'", conv)
}

func (f *reqFx) int64(stmt string, args ...any) int64 {
	f.t.Helper()
	var n int64
	if err := f.store.Read(func(q db.CoreConn) error {
		return scanRequired(f.ctx, q, stmt, args, &n)
	}); err != nil {
		f.t.Fatalf("%s: %v", stmt, err)
	}
	return n
}

type pair struct {
	a, b, arun, brun, ac, bc string
}

func (f *reqFx) pair(senderBusy bool) pair {
	p := pair{a: f.bot("a", "claude"), b: f.bot("b", "claude")}
	p.arun, p.brun = f.run(p.a), f.run(p.b)
	if senderBusy {
		f.exec("UPDATE runs SET agent_status='working' WHERE id=?", p.arun)
	}
	p.ac, p.bc = f.conv(p.a), f.conv(p.b)
	return p
}

func (f *reqFx) steer(bot, crid, turn, created string) string {
	q := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,created_at) VALUES(?,?,'web','queued','ok',?,?)", q, f.conv(bot), crid, created)
	f.exec("INSERT INTO codex_steers(bot_id,client_request_id,turn_id,text_hash,delivery,message_id,created_at) VALUES(?,?,?,'h','pending',NULL,?)", bot, crid, turn, created)
	return q
}

func TestSupplementedRepliesKeepTheFirstAndTheLastWhenTheyDoNotAllFit(t *testing.T) {
	t.Parallel()
	all := lcaux.JoinReplies([]string{"A", "B", "C"}, 100)
	if !(strings.Index(all, "A") < strings.Index(all, "B") && strings.Index(all, "B") < strings.Index(all, "C")) || strings.Contains(all, "略") {
		t.Fatal(all)
	}
	long := lcaux.JoinReplies([]string{strings.Repeat("a", 80), strings.Repeat("x", 20) + strings.Repeat("m", 80), strings.Repeat("z", 80)}, 200)
	if !strings.Contains(long, "【第 2／3 段】") || strings.Count(long, "m") != 0 || !strings.Contains(long, strings.Repeat("x", 20)) || !strings.Contains(long, "完整內容見目標回合") {
		t.Fatal(long)
	}
	short := lcaux.JoinReplies([]string{strings.Repeat("a", 120), "zz"}, 100)
	if strings.Count(short, "z") != 2 || strings.Count(short, "a") < 50 {
		t.Fatal(short)
	}
}

func TestResultWaitsWhileAnInsertForTheTargetIsStillUnabsorbed(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	target := f.turn(p.bc, p.brun, "completed", db.Now(), db.Now())
	f.msg(p.bc, target, "user", "first request")
	f.msg(p.bc, target, "assistant", "ALPHA reply")
	queued := f.steer(p.b, "steer-1", target, db.Now())
	f.request(p.a, p.b, target, "delivered")
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 0 {
		t.Fatal("插話還沒併進目標回合，結果先不送")
	}
	f.exec("DELETE FROM turns WHERE id=?", queued)
	f.exec("DELETE FROM codex_steers WHERE client_request_id='steer-1'")
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 1 {
		t.Fatal("併完之後送一次")
	}
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 1 {
		t.Fatal("同一個通知鍵不重送")
	}
}

func TestAStaleUnabsorbedInsertDoesNotHoldTheResultForever(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	target := f.turn(p.bc, p.brun, "completed", db.Now(), db.Now())
	f.msg(p.bc, target, "assistant", "ALPHA reply")
	f.steer(p.b, "steer-2", target, db.IsoIn(-3600))
	f.request(p.a, p.b, target, "delivered")
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 1 {
		t.Fatal("排太久的插話不能無限擋住結果")
	}
}

func TestAnInsertQueuedLongAgoButAbsorbedJustNowStillHoldsTheResult(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	target := f.turn(p.bc, p.brun, "completed", db.Now(), db.Now())
	f.msg(p.bc, target, "user", "first request")
	f.msg(p.bc, target, "assistant", "ALPHA reply")
	q := f.steer(p.b, "steer-3", target, db.Now())
	f.exec("UPDATE turns SET created_at=? WHERE id=?", db.IsoIn(-3600), q)
	f.request(p.a, p.b, target, "delivered")
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 0 {
		t.Fatal("排很久、剛剛才插進去：等它併進去")
	}
}

func TestAnInsertBookedForAnotherTurnDoesNotHoldThisResult(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	target := f.turn(p.bc, p.brun, "completed", db.Now(), db.Now())
	elsewhere := f.turn(p.bc, p.brun, "completed", db.Now(), db.Now())
	f.msg(p.bc, target, "user", "first request")
	f.msg(p.bc, target, "assistant", "ALPHA reply")
	f.steer(p.b, "steer-4", elsewhere, db.Now())
	f.request(p.a, p.b, target, "delivered")
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 1 {
		t.Fatal("別的回合的插話帳不相干")
	}
}

func TestRestartFindsCompletedTurnBeforeRecheckingDeliveryPolicy(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	a, b := f.bot("a", "claude"), f.bot("b", "claude")
	run := f.run(b)
	id := f.request(a, b, "", "pending")
	turn := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at,completed_at) VALUES(?,?,?,'web','completed','ok',?,?,?)", turn, f.conv(b), run, "relay-request:"+id, db.Now(), db.Now())
	f.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), b)
	f.policy.denyDeliver = &PolicyError{Kind: DenyDenied, Reason: "would deny delivery"}
	f.deps = &Deps{Store: f.store, Locks: NewLocks(), Policy: f.policy, Prompter: f.prompter, Inbox: f.inbox}
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "answered" {
		t.Fatalf("state = %s", *st)
	}
	if tt := f.str("SELECT to_turn_id FROM relay_requests WHERE id=?", id); tt == nil || *tt != turn {
		t.Fatal("to_turn_id")
	}
}

func TestMixedTargetTurnDoesNotPublishItsReply(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	target := f.turn(p.bc, p.brun, "completed", db.Now(), db.Now())
	f.msg(p.bc, target, "user", "first request")
	f.msg(p.bc, target, "user", "other input")
	f.msg(p.bc, target, "assistant", "private mixed reply")
	f.request(p.a, p.b, target, "delivered")
	f.deps.Sweep(f.ctx)
	c := f.str("SELECT m.content FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.conversation_id=? AND t.queue_class='daemon' AND m.role='user'", p.ac)
	if c == nil || !strings.Contains(*c, "混入其他輸入") || strings.Contains(*c, "private mixed reply") {
		t.Fatalf("content = %v", c)
	}
}

func TestUnconfirmedNoticeIsNotReplayedAndAlertsOnce(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	a, b := f.bot("a", "claude"), f.bot("b", "claude")
	brun := f.run(b)
	ac, bc := f.conv(a), f.conv(b)
	target := f.turn(bc, brun, "completed", db.Now(), db.Now())
	id := f.request(a, b, target, "answered")
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,queue_class,created_at) VALUES(?,?,'web','failed','unknown',?,'daemon',?)", db.NewULID(), ac, "relay-result:"+id+":r0", db.Now())
	f.deps.Sweep(f.ctx)
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "failed" {
		t.Fatal(*st)
	}
	if n := f.int64("SELECT COUNT(*) FROM turns WHERE conversation_id=?", ac); n != 1 {
		t.Fatalf("turns = %d", n)
	}
	if f.inbox.count("relay_result_undeliverable:"+id) != 1 {
		t.Fatal("alerts once")
	}
}

func TestQueuedRequestIsDeniedAfterSenderIsDeleted(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	a, b := f.bot("a", "claude"), f.bot("b", "claude")
	request := db.NewULID()
	turn := db.NewULID()
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'stable','text','[]','pending',?)", request, a, b, db.Now())
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,created_at) VALUES(?,?,'web','queued','pending',?,?)", turn, f.conv(b), "relay-request:"+request, db.Now())
	f.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), a)
	f.policy.deny[[2]string{a, b}] = &PolicyError{Kind: DenyDenied, Reason: "sender deleted"}
	reason, err := f.deps.QueueDenial(f.ctx, turn)
	if err != nil || reason == nil || *reason != "sender deleted" {
		t.Fatalf("denial = %v %v", reason, err)
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "failed" {
		t.Fatal(*st)
	}
	if st := f.str("SELECT status FROM turns WHERE id=?", turn); *st == "queued" {
		t.Fatal("turn must be withdrawn")
	}
}

func TestQueuedExpertRequestIsWithdrawnWhenThePolicyNoLongerAdmitsTheSender(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	manager, executor := f.bot("mgr", "claude"), f.bot("exe", "claude")
	conv := f.conv(executor)
	request, turn := db.NewULID(), db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,prompt_text,client_request_id,queue_class,created_at) VALUES(?,?,'web','queued','pending','do the work',?,'relay',?)", turn, conv, "relay-request:"+request, db.Now())
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES(?,?,?,'demotion','do the work','[]',?,'pending',?)", request, manager, executor, turn, db.Now())
	f.policy.deny[[2]string{manager, executor}] = &PolicyError{Kind: DenyDenied, Reason: "executor 只接受 manager 的派工"}
	if r, err := f.deps.QueueDenial(f.ctx, turn); err != nil || r == nil {
		t.Fatalf("%v %v", r, err)
	}
	st, e := f.str("SELECT state FROM relay_requests WHERE id=?", request), f.str("SELECT error FROM relay_requests WHERE id=?", request)
	if *st != "failed" || e == nil || !strings.Contains(*e, "executor 只接受 manager") {
		t.Fatalf("%s %v", *st, e)
	}
	if s := f.str("SELECT status FROM turns WHERE id=?", turn); *s != "failed" || f.str("SELECT run_id FROM turns WHERE id=?", turn) != nil {
		t.Fatal("被撤回的 turn 不得認領到 run")
	}
	if r, _ := f.deps.QueueDenial(f.ctx, turn); r == nil || *r != msgAlreadyTerminal {
		t.Fatalf("second denial = %v", r)
	}
}

func TestOfflineSenderKeepsAnsweredObligation(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	a, b := f.bot("a", "claude"), f.bot("b", "claude")
	run := f.run(b)
	turn := f.turn(f.conv(b), run, "completed", db.Now(), db.Now())
	request := f.request(a, b, turn, "delivered")
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "answered" || f.str("SELECT notified_at FROM relay_requests WHERE id=?", request) != nil || f.int64("SELECT attempts FROM relay_requests WHERE id=?", request) != 0 {
		t.Fatal("answered, not notified")
	}
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "answered" {
		t.Fatal(*st)
	}
	arun := f.run(a)
	f.exec("UPDATE runs SET agent_status='working' WHERE id=?", arun)
	f.deps = &Deps{Store: f.store, Locks: NewLocks(), Policy: f.policy, Prompter: f.prompter, Inbox: f.inbox}
	f.deps.Sweep(f.ctx)
	if n := f.int64("SELECT COUNT(*) FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.queue_class='daemon' AND t.status='queued'", a); n != 1 {
		t.Fatalf("notices = %d", n)
	}
}

func TestFailedTargetQueuesOneNonRequestNoticeForBusySender(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	turn := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,?,'web','failed','failed',?,?)", turn, p.bc, p.brun, db.Now(), db.Now())
	request := f.request(p.a, p.b, turn, "delivered")
	f.deps.Sweep(f.ctx)
	f.deps.Sweep(f.ctx)
	if n := f.int64("SELECT COUNT(*) FROM turns WHERE conversation_id=? AND queue_class='daemon'", p.ac); n != 1 {
		t.Fatalf("notices = %d", n)
	}
	c := f.str("SELECT m.content FROM turns t JOIN messages m ON m.turn_id=t.id AND m.role='user' WHERE t.conversation_id=? AND t.queue_class='daemon'", p.ac)
	if !strings.Contains(*c, "目標回合失敗") || !strings.Contains(*c, request) {
		t.Fatal(*c)
	}
	if c := f.prompter.calls[0]; !c.Src.DaemonNotice || c.Src.From == nil || *c.Src.From != p.b || c.Key != "relay-result:"+request+":r0" {
		t.Fatalf("call = %+v", c)
	}
	nt := f.str("SELECT id FROM turns WHERE conversation_id=? AND queue_class='daemon'", p.ac)
	f.exec("UPDATE turns SET status='in_flight',delivery='ok',delivery_verified=1,run_id=? WHERE id=?", p.arun, *nt)
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", request); *st != "notified" || f.str("SELECT processed_at FROM relay_requests WHERE id=?", request) != nil {
		t.Fatal("notified, not processed")
	}
	f.exec("UPDATE turns SET status='completed',completed_at=? WHERE id=?", db.Now(), *nt)
	f.deps.Sweep(f.ctx)
	if f.str("SELECT processed_at FROM relay_requests WHERE id=?", request) == nil {
		t.Fatal("processed")
	}
	if n := f.int64("SELECT COUNT(*) FROM relay_requests"); n != 1 {
		t.Fatal(n)
	}
}

func TestClaudeAPIAdvisorStoppedReconcileFailsRequestOnStartRefusal(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	a, b := f.bot("mgr", "claude"), f.bot("adv", "claude-api")
	api := &fakeAPIBots{failure: ptrS("start_failed:api_bot_disabled")}
	f.deps.APIBots = api
	request := f.request(a, b, "", "pending")
	f.deps.Sweep(f.ctx)
	st, e := f.str("SELECT state FROM relay_requests WHERE id=?", request), f.str("SELECT error FROM relay_requests WHERE id=?", request)
	if *st != "failed" || e == nil || *e != "start_failed:api_bot_disabled" || api.starts != 1 {
		t.Fatalf("%s %v", *st, e)
	}
	g := newReqFx(t)
	a2, b2 := g.bot("mgr", "claude"), g.bot("adv", "claude-api")
	r2 := g.request(a2, b2, "", "pending")
	g.deps.Sweep(g.ctx)
	if st := g.str("SELECT state FROM relay_requests WHERE id=?", r2); *st != "pending" {
		t.Fatal("without the api bot port the request must stay pending")
	}
	h := newReqFx(t)
	h.deps.APIBots = &fakeAPIBots{reached: true}
	a3, b3 := h.bot("mgr", "claude"), h.bot("adv", "claude-api")
	r3 := h.request(a3, b3, "", "pending")
	h.deps.Sweep(h.ctx)
	if e := h.str("SELECT error FROM relay_requests WHERE id=?", r3); e == nil || *e != "api_total_cap_reached:cap=$5:spent=$6" {
		t.Fatalf("cap error = %v", e)
	}
}

func ptrS(s string) *string { return &s }

func TestASupplementedResultIsSentOnceAfterTheInsertIsAbsorbed(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	f.exec("UPDATE bots SET kind='agy' WHERE id=?", p.b)
	target := f.turn(p.bc, p.brun, "completed", db.Now(), db.Now())
	f.msg(p.bc, target, "user", "first request")
	f.msg(p.bc, target, "assistant", "ALPHA reply")
	f.msg(p.bc, target, "assistant", "BETA reply")
	queued := f.steer(p.b, "steer-6", target, db.Now())
	f.request(p.a, p.b, target, "delivered")
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 0 {
		t.Fatal("插話還沒併進去，結果先不送")
	}
	f.exec("DELETE FROM turns WHERE id=?", queued)
	f.exec("DELETE FROM codex_steers WHERE client_request_id='steer-6'")
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,sent_via,created_at) VALUES(?,?,?,'user','補充的話','web','supplement',?)", db.NewULID(), p.bc, target, db.Now())
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 1 {
		t.Fatal("併完之後只送一次")
	}
	body := f.str("SELECT m.content FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.conversation_id=? AND t.client_request_id LIKE 'relay-result:%' AND m.role='user'", p.ac)
	if !strings.Contains(*body, "中間有使用者補充") || !strings.Contains(*body, "ALPHA reply") || !strings.Contains(*body, "BETA reply") {
		t.Fatal(*body)
	}
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) != 1 {
		t.Fatal("同一個通知鍵不重送")
	}
}

type followFx struct {
	*reqFx
	p      pair
	t0, id string
}

func newFollowFx(t *testing.T, created, notified time.Duration) *followFx {
	f := newReqFx(t)
	p := f.pair(true)
	t0 := f.turn(p.bc, p.brun, "completed", at(created), at(created+time.Second))
	id := db.NewULID()
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at,notified_at) VALUES(?,?,?,'key','text','[]',?,'notified',?,?)", id, p.a, p.b, t0, at(created), at(notified))
	return &followFx{reqFx: f, p: p, t0: t0, id: id}
}

func (f *followFx) own(status string, off time.Duration, reply *string) string {
	tid := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,?,'external',?,'ok',?)", tid, f.p.bc, f.p.brun, status, at(off))
	if reply != nil {
		f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant',?,'hook',?)", db.NewULID(), f.p.bc, tid, *reply, at(off))
	}
	return tid
}

type noticeRow struct{ id, content string }

func (f *followFx) list() []noticeRow {
	var out []noticeRow
	_ = f.store.Read(func(q db.CoreConn) error {
		rs, err := q.QueryContext(f.ctx, "SELECT t.id,m.content FROM turns t JOIN messages m ON m.turn_id=t.id AND m.role='user' WHERE t.conversation_id=? AND t.client_request_id LIKE ? ORDER BY t.created_at, t.rowid", f.p.ac, "relay-result:"+f.id+":f:%")
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r noticeRow
			if err := rs.Scan(&r.id, &r.content); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rs.Err()
	})
	return out
}

func (f *followFx) finish(turn string) {
	for _, st := range []string{"in_flight", "completed"} {
		f.exec("UPDATE turns SET status=?,completed_at=? WHERE id=?", st, at(0), turn)
	}
}

func TestFollowupNotifiesSelfContinuedTurnsUntilNewWorkStarts(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	cfg := FollowCfg{WindowSec: 7200, MergeSec: 0}
	if err := f.deps.followup(f.ctx, f.id, cfg); err != nil || len(f.list()) != 0 {
		t.Fatal(err)
	}
	notified := f.str("SELECT notified_at FROM relay_requests WHERE id=?", f.id)
	v := f.deps.FollowupView(f.ctx, f.id, f.p.a, f.p.b, &f.t0, notified, cfg)
	if v["state"] != "waiting" || v["notices"] != int64(1) {
		t.Fatalf("view = %v", v)
	}
	s1 := f.own("in_flight", -2*time.Second, ptrS("check 通過，已 push"))
	_ = f.deps.followup(f.ctx, f.id, cfg)
	if len(f.list()) != 0 {
		t.Fatal("進行中的回合先等")
	}
	f.exec("UPDATE turns SET status='completed',completed_at=? WHERE id=?", at(0), s1)
	_ = f.deps.followup(f.ctx, f.id, cfg)
	_ = f.deps.followup(f.ctx, f.id, cfg)
	n := f.list()
	if len(n) != 1 || !strings.Contains(n[0].content, "後續，第 2 則，最終：否") || !strings.Contains(n[0].content, "check 通過，已 push") || !strings.Contains(n[0].content, f.id) {
		t.Fatalf("同一回合只通知一次: %+v", n)
	}
	f.finish(n[0].id)
	f.own("completed", -1*time.Second, ptrS("第二輪"))
	_ = f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200, MergeSec: 3600})
	if len(f.list()) != 1 {
		t.Fatal("間隔內合併")
	}
	_ = f.deps.followup(f.ctx, f.id, cfg)
	n = f.list()
	if len(n) != 2 || !strings.Contains(n[1].content, "第 3 則") || !strings.Contains(n[1].content, "第二輪") {
		t.Fatalf("%+v", n)
	}
	f.finish(n[1].id)
	human := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,?,'external','completed','ok',?,?)", human, f.p.bc, f.p.brun, at(100*time.Millisecond), at(150*time.Millisecond))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'user','換做別的事','hook',?)", db.NewULID(), f.p.bc, human, at(100*time.Millisecond))
	f.own("completed", 200*time.Millisecond, ptrS("新工作之後"))
	_ = f.deps.followup(f.ctx, f.id, cfg)
	if len(f.list()) != 2 {
		t.Fatal("new work ends the follow-up")
	}
	if v := f.deps.FollowupView(f.ctx, f.id, f.p.a, f.p.b, &f.t0, notified, cfg); v["state"] != "ended" {
		t.Fatalf("view = %v", v)
	}
}

func TestFollowupCountsResultTurnsOfOwnChildRequests(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	c := f.bot("c", "claude")
	child := db.NewULID()
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'child','do it','[]','answered',?)", child, f.p.b, c, at(-4500*time.Millisecond))
	result := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,queue_class,created_at,completed_at) VALUES(?,?,'web','completed','ok',?,'daemon',?,?)", result, f.p.bc, "relay-result:"+child+":r0", at(-1*time.Second), at(-900*time.Millisecond))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'user','子請求的結果通知','web',?)", db.NewULID(), f.p.bc, result, at(-1*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant','最終報告：PR 已開，驗收通過','hook',?)", db.NewULID(), f.p.bc, result, at(-900*time.Millisecond))
	_ = f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200})
	n := f.list()
	if len(n) != 1 || !strings.Contains(n[0].content, "後續，第 2 則") || !strings.Contains(n[0].content, "最終報告：PR 已開，驗收通過") {
		t.Fatalf("目標的最終報告要送回來源: %+v", n)
	}
}

func TestFollowupEndsAtResultOfAChildRequestItDidNotSend(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	d, c := f.bot("d", "claude"), f.bot("c", "claude")
	foreign := db.NewULID()
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,'foreign','do it','[]','answered',?)", foreign, d, c, at(-4500*time.Millisecond))
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,queue_class,created_at,completed_at) VALUES(?,?,'web','completed','ok',?,'daemon',?,?)", db.NewULID(), f.p.bc, "relay-result:"+foreign+":r0", at(-1*time.Second), at(-900*time.Millisecond))
	cfg := FollowCfg{WindowSec: 7200}
	_ = f.deps.followup(f.ctx, f.id, cfg)
	notified := at(-3 * time.Second)
	if v := f.deps.FollowupView(f.ctx, f.id, f.p.a, f.p.b, &f.t0, &notified, cfg); v["state"] != "ended" {
		t.Fatalf("view = %v", v)
	}
	if len(f.list()) != 0 {
		t.Fatal("no follow-up")
	}
}

func TestRepeatAndToolLogDetection(t *testing.T) {
	t.Parallel()
	x := "x a b c"
	y := "a  b\n c"
	if !(IsRepeat("a  b\nc", []*string{&x}) || IsRepeat("a b c", []*string{&y})) {
		t.Fatal("repeat")
	}
	old := "舊內容"
	if IsRepeat("新內容", []*string{&old, nil}) {
		t.Fatal("new content")
	}
	if !ToolLogOnly("● Ran cargo test\n  └ ok\n$ ls") || ToolLogOnly("● Ran cargo test\n全部通過，已 push") || ToolLogOnly("   \n") {
		t.Fatal("tool log")
	}
	if !IsRepeat(" \n ", nil) {
		t.Fatal("blank is a repeat")
	}
}

func TestFollowupStaysQuietForRepeatsSilentTurnsAndToolLogs(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -9*time.Second, -7*time.Second)
	cfg := FollowCfg{WindowSec: 7200}
	f.own("completed", -6*time.Second, ptrS("畫面：測試通過 12/12"))
	_ = f.deps.followup(f.ctx, f.id, cfg)
	n := f.list()
	if len(n) != 1 {
		t.Fatalf("%+v", n)
	}
	f.finish(n[0].id)
	f.own("completed", -5*time.Second, ptrS("畫面：測試通過   12/12\n"))
	_ = f.deps.followup(f.ctx, f.id, cfg)
	if len(f.list()) != 1 {
		t.Fatal("重複內容不送")
	}
	f.own("completed", -4*time.Second, nil)
	f.own("completed", -3*time.Second, nil)
	f.own("completed_fallback", -2*time.Second, ptrS("● Ran cargo test\n  └ ok"))
	_ = f.deps.followup(f.ctx, f.id, cfg)
	if len(f.list()) != 1 {
		t.Fatal("無內容的回合不單獨通知")
	}
	f.own("completed", -1*time.Second, ptrS("新進度：已 push"))
	_ = f.deps.followup(f.ctx, f.id, cfg)
	n = f.list()
	if len(n) != 2 || !strings.Contains(n[1].content, "新進度：已 push") || !strings.Contains(n[1].content, "另有 3 個自續回合無回覆") {
		t.Fatalf("%+v", n)
	}
}

func TestFollowupStopsAfterTheWindow(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -9000*time.Second, -8000*time.Second)
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,?,'external','completed','ok',?,?)", db.NewULID(), f.p.bc, f.p.brun, at(-100*time.Millisecond), at(-50*time.Millisecond))
	_ = f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200})
	if n := f.int64("SELECT COUNT(*) FROM turns WHERE conversation_id=?", f.p.ac); n != 0 {
		t.Fatal("逾時（2 小時）後不再通知")
	}
}

func TestPendingRequestIsDeliveredWithTheRecordedBasisAndTheDeputyNote(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	f.policy.basis = ptrS("specialist:p1")
	id := db.NewULID()
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,redirected_from) VALUES(?,?,?,'k','請看','[\"att-1\"]','pending',?,?)", id, p.a, p.b, db.Now(), p.a)
	f.deps.Sweep(f.ctx)
	if f.prompter.n() != 1 {
		t.Fatal("not delivered")
	}
	c := f.prompter.calls[0]
	if c.Bot != p.b || c.Key != "relay-request:"+id || len(c.Files) != 1 || c.Files[0] != "att-1" || c.Src.DaemonNotice || c.Src.Auth == nil || *c.Src.Auth != "specialist:p1" || *c.Src.From != p.a {
		t.Fatalf("call = %+v", c)
	}
	if !strings.HasPrefix(c.Text, "[原本送給管理者 a，") || !strings.HasSuffix(c.Text, "\n\n請看") {
		t.Fatal(c.Text)
	}
	if tt := f.str("SELECT to_turn_id FROM relay_requests WHERE id=?", id); tt == nil {
		t.Fatal("to_turn_id recorded")
	}
}

func TestPolicyRefusalAndUnwiredPortsNeverDeliverOrSettleSilently(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.policy.deny[[2]string{p.a, p.b}] = &PolicyError{Kind: DenyUnavailable}
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "pending" || f.prompter.n() != 0 {
		t.Fatal("unavailable policy must leave the request pending and undelivered")
	}
	f.policy.deny[[2]string{p.a, p.b}] = &PolicyError{}
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "pending" || f.prompter.n() != 0 {
		t.Fatal("a zero PolicyError means unavailable, not allowed")
	}
	f.deps.Policy = nil
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "pending" || f.prompter.n() != 0 {
		t.Fatal("nil policy must refuse")
	}
	f.deps.Policy = f.policy
	f.policy.deny[[2]string{p.a, p.b}] = &PolicyError{Kind: DenyMemberDisabled, Reason: "member disabled"}
	f.deps.Sweep(f.ctx)
	if st, e := f.str("SELECT state FROM relay_requests WHERE id=?", id), f.str("SELECT error FROM relay_requests WHERE id=?", id); *st != "failed" || *e != "member disabled" {
		t.Fatal("a member-disabled refusal fails the request")
	}

	g := newReqFx(t)
	q := g.pair(true)
	target := g.turn(q.bc, q.brun, "completed", db.Now(), db.Now())
	id2 := g.request(q.a, q.b, target, "answered")
	g.exec("UPDATE relay_requests SET attempts=4 WHERE id=?", id2)
	g.deps.Inbox = nil
	g.deps.Sweep(g.ctx)
	if st := g.str("SELECT state FROM relay_requests WHERE id=?", id2); *st != "answered" {
		t.Fatal("without the inbox the request must not be failed silently")
	}
	g.deps.Inbox = g.inbox
	g.deps.Sweep(g.ctx)
	if st := g.str("SELECT state FROM relay_requests WHERE id=?", id2); *st != "failed" || g.inbox.count("relay_result_undeliverable:"+id2) != 1 {
		t.Fatal("retry limit alerts and fails")
	}

	h := newReqFx(t)
	r := h.pair(true)
	t3 := h.turn(r.bc, r.brun, "completed", db.Now(), db.Now())
	id3 := h.request(r.a, r.b, t3, "delivered")
	h.deps.Prompter = nil
	h.deps.Sweep(h.ctx)
	if st := h.str("SELECT state FROM relay_requests WHERE id=?", id3); *st != "answered" || h.notices(r.ac) != 0 {
		t.Fatal("nil prompter: answered, no notice")
	}
	h.policy.deny[[2]string{r.a, r.b}] = &PolicyError{Kind: DenyDenied, Reason: "no longer allowed"}
	h.deps.Prompter = h.prompter
	h.deps.Sweep(h.ctx)
	if st, e := h.str("SELECT state FROM relay_requests WHERE id=?", id3), h.str("SELECT error FROM relay_requests WHERE id=?", id3); *st != "failed" || *e != "no longer allowed" || h.inbox.count("relay_result_undeliverable:"+id3) != 1 || h.prompter.n() != 0 {
		t.Fatal("a denied result notice alerts instead of sending")
	}
}

func TestDeliveryErrorsRetryThenAlertAndConflictKeepsPending(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.prompter.err = ports.NewLcConflict("busy", nil)
	f.deps.Sweep(f.ctx)
	if f.int64("SELECT attempts FROM relay_requests WHERE id=?", id) != 0 {
		t.Fatal("conflict does not count")
	}
	f.prompter.err = errors.New("transient")
	for i := 0; i < 3; i++ {
		f.deps.Sweep(f.ctx)
	}
	if f.int64("SELECT attempts FROM relay_requests WHERE id=?", id) != 3 {
		t.Fatal("three transient attempts")
	}
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "failed" || f.inbox.count("relay_request_undeliverable:"+id) != 1 {
		t.Fatal("fourth failure alerts")
	}
	id2 := f.request(p.a, p.b, "", "pending")
	f.prompter.err = &ports.LcError{Kind: ports.LcForbidden}
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id2); *st != "failed" {
		t.Fatal("a permanent error fails at once")
	}
}

func TestWithdrawNotifiesEverySenderOfTheTurnAndRefusesCollisions(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	x, y, target := f.bot("x", "claude"), f.bot("y", "claude"), f.bot("t", "claude")
	conv := f.conv(target)
	turn := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,queue_class,created_at) VALUES(?,?,'web','queued','pending','relay',?)", turn, conv, db.Now())
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,relay_auth,created_at) VALUES(?,?,?,'user','one','web',?,'specialist:p1',?)", db.NewULID(), conv, turn, x, db.Now())
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES(?,?,?,'user','two','web',?,?)", db.NewULID(), conv, turn, y, db.Now())
	den, err := f.deps.Denial(f.ctx, turn)
	if err != nil || den == nil {
		t.Fatalf("%v %v", den, err)
	}
	if den.Reason != msgSpecialistGone || len(den.notify) != 2 || den.notify[0].From != x || den.notify[1].From != y || den.notify[1].Why != msgPlainWithdrawn {
		t.Fatalf("denial = %+v", den)
	}
	f.policy.deny[[2]string{x, target}] = &PolicyError{Kind: DenyDenied, Reason: "x denied"}
	f.exec("UPDATE projects SET mode='expert' WHERE id=?", f.pid)
	den, _ = f.deps.Denial(f.ctx, turn)
	if den.Reason != "x denied" {
		t.Fatalf("policy reason wins: %+v", den)
	}
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at) VALUES(?,?,?,?,'real','[]','pending',?)", db.NewULID(), y, target, WithdrawnPrefix+turn, db.Now())
	if ok, err := f.deps.WithdrawTurn(f.ctx, turn, den); ok || err == nil {
		t.Fatal("a colliding record must abort the withdrawal")
	}
	if st := f.str("SELECT status FROM turns WHERE id=?", turn); *st != "queued" {
		t.Fatal("turn left queued")
	}
	f.exec("DELETE FROM relay_requests WHERE prompt_text='real'")
	if ok, err := f.deps.WithdrawTurn(f.ctx, turn, den); !ok || err != nil {
		t.Fatal(err)
	}
	if n := f.int64("SELECT COUNT(*) FROM relay_requests WHERE client_request_id=? AND state='failed'", WithdrawnPrefix+turn); n != 2 {
		t.Fatalf("records = %d", n)
	}
	if ok, _ := f.deps.WithdrawTurn(f.ctx, turn, den); ok {
		t.Fatal("second withdraw is a no-op")
	}
}


func TestUserWithdrawRelayTurnSettlesEverySharingRequestExactlyOnce(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	x, y, target := f.bot("x", "claude"), f.bot("y", "claude"), f.bot("t", "claude")
	conv := f.conv(target)
	r2 := f.request(y, target, "", "delivered")
	turn := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,queue_class,awaits_idle,created_at) VALUES(?,?,'external','queued','pending',?,'relay',1,?)", turn, conv, "relay-request:"+r2, db.Now())
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES(?,?,?,'user','one','web',?,?)", db.NewULID(), conv, turn, x, db.Now())
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES(?,?,?,'user','two','web',?,?)", db.NewULID(), conv, turn, y, db.Now())
	r1 := f.request(x, target, turn, "pending")
	done, err := f.deps.WithdrawTurnByUser(f.ctx, turn)
	if err != nil || !done {
		t.Fatal(done, err)
	}
	if st := f.str("SELECT status FROM turns WHERE id=?", turn); *st != "failed" {
		t.Fatal("turn =", *st)
	}
	for _, id := range []string{r1, r2} {
		if st := f.str("SELECT state||'|'||error FROM relay_requests WHERE id=?", id); *st != "failed|"+msgUserWithdrawn {
			t.Fatalf("request %s = %s", id, *st)
		}
	}
	if n := f.int64("SELECT COUNT(*) FROM relay_requests WHERE client_request_id=? AND state='failed' AND error=?", WithdrawnPrefix+turn, msgUserWithdrawn); n != 2 {
		t.Fatalf("notify records = %d, want one per sender", n)
	}
	if n := f.int64("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='system' AND content LIKE '%放回輸入框%'", turn); n != 0 {
		t.Fatal("relay withdraw note must not claim the text went back to the input")
	}
	done, err = f.deps.WithdrawTurnByUser(f.ctx, turn)
	if err != nil || done {
		t.Fatal("second withdraw must be a no-op", done, err)
	}
	if n := f.int64("SELECT COUNT(*) FROM relay_requests WHERE client_request_id=?", WithdrawnPrefix+turn); n != 2 {
		t.Fatalf("notify records after second withdraw = %d", n)
	}
	other := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,queue_class,awaits_idle,created_at) VALUES(?,?,'web','queued','pending','user',1,?)", other, conv, db.Now())
	if done, err := f.deps.WithdrawTurnByUser(f.ctx, other); err != nil || done {
		t.Fatal("user lane turn is not withdrawn here", done, err)
	}
	if st := f.str("SELECT status FROM turns WHERE id=?", other); *st != "queued" {
		t.Fatal("user lane turn changed:", *st)
	}
}

func TestUserWithdrawRacingClaimNeverBothSendsAndWithdraws(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	x, target := f.bot("x", "claude"), f.bot("t", "claude")
	conv := f.conv(target)
	runID := db.NewULID()
	f.exec("INSERT INTO runs(id,bot_id,state,started_at) VALUES(?,?,?,?)", runID, target, "running", db.Now())
	for i := range 20 {
		turn := db.NewULID()
		f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,queue_class,awaits_idle,created_at) VALUES(?,?,'external','queued','pending','relay',1,?)", turn, conv, db.Now())
		reqID := f.request(x, target, turn, "pending")
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _ = f.deps.WithdrawTurnByUser(f.ctx, turn)
		}()
		go func() {
			defer wg.Done()
			<-start
			_ = f.store.Write(f.ctx, func(q db.CoreConn) error {
				_, err := turnctl.ClaimQueued(f.ctx, q, turn, runID)
				return err
			})
		}()
		close(start)
		wg.Wait()
		turnStatus := f.str("SELECT status FROM turns WHERE id=?", turn)
		reqState := f.str("SELECT state FROM relay_requests WHERE id=?", reqID)
		withdrawn := *turnStatus == "failed" && *reqState == "failed"
		claimed := *turnStatus == "in_flight" && *reqState == "pending"
		if withdrawn == claimed {
			t.Fatalf("iter %d: turn=%s request=%s, want exactly one winner", i, *turnStatus, *reqState)
		}
	}
}

func TestOriginRequestForFindsTheInFlightRequestTurn(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	a, b := f.bot("a", "claude"), f.bot("b", "claude")
	turn := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES(?,?,'web','in_flight','ok',?)", turn, f.conv(b), db.Now())
	id := f.request(a, b, turn, "delivered")
	var got *string
	_ = f.store.Read(func(q db.CoreConn) error {
		var err error
		got, err = OriginRequestFor(f.ctx, q, b)
		return err
	})
	if got == nil || *got != id {
		t.Fatalf("origin = %v", got)
	}
}

func TestFollowCfgReadsTheEnvironment(t *testing.T) {
	t.Setenv("AM_RELAY_FOLLOWUP_SEC", " 60 ")
	t.Setenv("AM_RELAY_FOLLOWUP_MERGE_SEC", "-1")
	if c := FollowCfgFromEnv(); c.WindowSec != 60 || c.MergeSec != 120 {
		t.Fatalf("%+v", c)
	}
}

func TestRelayRequestSQLMatchesTheRustFileVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../daemon/src/runners/relay_requests.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := regexp.MustCompile(`\\\n\s*`).ReplaceAllString(string(src), "")
	for name, stmt := range map[string]string{
		"sqlTurnSenders": sqlTurnSenders, "sqlDenialRequest": sqlDenialRequest, "sqlWithdrawRequest": sqlWithdrawRequest,
		"sqlWithdrawInsert": sqlWithdrawInsert, "sqlWithdrawSame": sqlWithdrawSame, "sqlOriginRequest": sqlOriginRequest,
		"sqlSweepProcessed": sqlSweepProcessed, "sqlSweepIDs": sqlSweepIDs, "sqlTurnCreated": sqlTurnCreated,
		"sqlFollowRowsTmpl": sqlFollowRowsTmpl, "sqlFollowNoticesTmpl": sqlFollowNoticesTmpl, "sqlChildRequestAt": sqlChildRequestAt,
		"sqlFollowupIDsTmpl": sqlFollowupIDsTmpl, "sqlFollowRow": sqlFollowRow, "sqlNoticeExists": sqlNoticeExists,
		"sqlSlotBusy": sqlSlotBusy, "sqlBotKind": sqlBotKind, "sqlStatusReplyTmpl": sqlStatusReplyTmpl,
		"sqlReplyOfTmpl": sqlReplyOfTmpl, "sqlPrevNotice": sqlPrevNotice, "sqlReconcileRow": sqlReconcileRow,
		"sqlExistingTurn": sqlExistingTurn, "sqlMarkUnavailable": sqlMarkUnavailable, "sqlCluster": sqlCluster,
		"sqlFailPending": sqlFailPending, "sqlHasInflight": sqlHasInflight, "sqlFailUndeliverable": sqlFailUndeliverable,
		"sqlAttemptPlus": sqlAttemptPlus, "sqlTargetTurn": sqlTargetTurn, "sqlAdvance": sqlAdvance,
		"sqlInsertUnabsorbed": sqlInsertUnabsorbed, "sqlResultTmpl": sqlResultTmpl,
		"sqlPreviousNotice": sqlPreviousNotice, "sqlSetNoticeTurn": sqlSetNoticeTurn, "sqlMarkNotified": sqlMarkNotified,
		"sqlFailUnconfirmed": sqlFailUnconfirmed, "sqlNoticeAttempt": sqlNoticeAttempt, "sqlFailRetryLimit": sqlFailRetryLimit,
		"sqlFailDenied": sqlFailDenied, "sqlFailNoticeUnknown": sqlFailNoticeUnknown,
	} {
		if !strings.Contains(rust, stmt) {
			t.Errorf("%s is not verbatim in relay_requests.rs:\n%s", name, stmt)
		}
	}
	if !strings.Contains(rust, db.MixedTurnInputSQL) {
		predicates, err := os.ReadFile("../../../../crates/am-base/src/db/predicates.rs")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(predicates), db.MixedTurnInputSQL) {
			t.Errorf("mixed input SQL drifted: %s", db.MixedTurnInputSQL)
		}
	}
	for _, c := range []string{`pub const WITHDRAWN_PREFIX: &str = "withdrawn:";`, "const INSERT_ABSORB_WAIT_SECS: i64 = 600;", `get("AM_RELAY_FOLLOWUP_SEC", 7200)`, `get("AM_RELAY_FOLLOWUP_MERGE_SEC", 120)`, msgPlainWithdrawn, msgBasisMissing, msgDeputyGone, msgSpecialistGone, msgAlreadyTerminal, errUndeliverable, errTemporarilyNoDeliver} {
		if !strings.Contains(rust, c) {
			t.Errorf("drifted: %s", c)
		}
	}
	grant, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/relay_grant.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(grant), `format!("`+sqlRelayAllowedTmpl+`", relay_allowed_sql("ra.f", "ra.t", "ra.a"))`) {
		t.Error("relay_allowed_params_sql drifted from relay_grant.rs")
	}
	dbrs, err := os.ReadFile("../../../../crates/am-base/src/db.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dbrs), `format!("COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', {col}), {col})")`) || tsSQL("c") != "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', c), c)" {
		t.Error("ts_sql drifted from db.rs")
	}
	sd, err := os.ReadFile("../../../../daemon/src/specialist_dispatch.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sd), sqlExpertInternal) || !strings.Contains(string(sd), "Err(_) => Some(String::new())") {
		t.Error("expert_internal drifted from specialist_dispatch.rs")
	}
}

func TestTheFollowupWindowArithmeticIsChronosCheckedArithmetic(t *testing.T) {
	base := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	if c, ok := WindowCutoff(base, FollowCfg{WindowSec: 9223372037}); !ok || c != "1734-09-01T00:12:43.000Z" {
		t.Fatalf("cutoff %q %v", c, ok)
	}
	if u, ok := ShiftSecs(base, 9223372037); !ok || isoMillis(u) != "2319-03-22T23:47:17.000Z" {
		t.Fatalf("until %v %v", u, ok)
	}
	edge := time.Date(262142, 12, 31, 23, 59, 58, 0, time.UTC)
	if _, ok := ShiftSecs(edge, 1); !ok {
		t.Fatal("the last chrono second is in range")
	}
	if _, ok := ShiftSecs(edge, 2); ok {
		t.Fatal("past chrono's last year")
	}
	if _, ok := ShiftSecs(time.Date(-262143, 1, 1, 0, 0, 1, 0, time.UTC), -2); ok {
		t.Fatal("before chrono's first year")
	}
	if got := isoMillis(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)); got != "+10000-01-01T00:00:00.000Z" {
		t.Fatal(got)
	}
	if s, ok := secsSince("1700-01-01T00:00:00.500Z", base); !ok || s != 10317283199 {
		t.Fatalf("secsSince %d", s)
	}
	if s, _ := secsSince("2026-12-11T00:00:01.500Z", base); s != -1 {
		t.Fatalf("secsSince truncates toward zero: %d", s)
	}
	if s, _ := secsSince("2026-12-11T00:00:01.200Z", base.Add(700*time.Millisecond)); s != 0 {
		t.Fatalf("-0.5 s truncates to 0: %d", s)
	}
	for _, secs := range []int64{math.MaxInt64, math.MaxInt64 - base.Unix() - 1, math.MinInt64, -math.MaxInt64} {
		if _, ok := ShiftSecs(base, secs); ok {
			t.Fatalf("%d s is outside chrono's range", secs)
		}
	}
}

func TestAFollowupWindowPastTimeDurationStillWaits(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	cfg := FollowCfg{WindowSec: 9223372037}
	if err := f.deps.followup(f.ctx, f.id, cfg); err != nil {
		t.Fatal(err)
	}
	notified := f.str("SELECT notified_at FROM relay_requests WHERE id=?", f.id)
	n, _ := time.Parse(time.RFC3339Nano, *notified)
	want := time.Unix(n.Unix()+9223372037, int64(n.Nanosecond())).UTC().Format("2006-01-02T15:04:05.000Z")
	if v := f.deps.FollowupView(f.ctx, f.id, f.p.a, f.p.b, &f.t0, notified, cfg); v["state"] != "waiting" || v["until"] != want {
		t.Fatalf("view = %v, want until %s", v, want)
	}
}

func TestFollowUntilKeepsChronosLeapSecond(t *testing.T) {
	for _, c := range []struct {
		in     string
		window int64
		want   string
	}{
		{"2016-12-31T23:59:60Z", 1, "2017-01-01T00:00:00.000Z"},
		{"2016-12-31T23:59:60.250Z", 1, "2017-01-01T00:00:00.250Z"},
		{"2016-12-31T23:59:60Z", 0, "2016-12-31T23:59:60.000Z"},
		{"2016-12-31T23:59:60Z", 9223372037, "2309-04-12T23:47:16.000Z"},
		{"2016-12-31T23:59:59Z", 1, "2017-01-01T00:00:00.000Z"},
	} {
		if got, parsed, ok := FollowUntil(c.in, c.window); !parsed || !ok || got != c.want {
			t.Errorf("%s + %d: %q %v %v, want %s", c.in, c.window, got, parsed, ok, c.want)
		}
	}
	if _, parsed, ok := FollowUntil("2026-12-11T00:00:00Z", 8250000000000); !parsed || ok {
		t.Fatal("past chrono's last year")
	}
	if _, parsed, _ := FollowUntil("not a time", 1); parsed {
		t.Fatal("unparsable")
	}
}

func TestTheFollowupViewOfALeapSecondNoticeMatchesChrono(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	leap := "2016-12-31T23:59:60Z"
	if v := f.deps.FollowupView(f.ctx, f.id, f.p.a, f.p.b, &f.t0, &leap, FollowCfg{WindowSec: 1}); v["until"] != "2017-01-01T00:00:00.000Z" {
		t.Fatalf("view = %v", v)
	}
}

func TestTheSweepSendsAFollowupUnderAWindowPastTimeDuration(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	f.own("completed", -2*time.Second, ptrS("背景任務完成"))
	notified := f.str("SELECT notified_at FROM relay_requests WHERE id=?", f.id)
	n, _ := time.Parse(time.RFC3339Nano, *notified)
	want := time.Unix(n.Unix()+9223372037, int64(n.Nanosecond())).UTC().Format("2006-01-02T15:04:05.000Z")
	f.deps.followupSweep(f.ctx, FollowCfg{WindowSec: 9223372037})
	got := f.list()
	if len(got) != 1 || !strings.Contains(got[0].content, "背景任務完成") || !strings.Contains(got[0].content, "直到目標開始新工作或 "+want+"。") {
		t.Fatalf("want until %s: %+v", want, got)
	}
}

func TestAFollowupWhoseUntilChronoCannotRepresentFailsAtTheNotice(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	f.own("completed", -2*time.Second, ptrS("背景任務完成"))
	cfg := FollowCfg{WindowSec: 8250000000000}
	f.deps.followupSweep(f.ctx, cfg)
	if err := f.deps.followup(f.ctx, f.id, cfg); err == nil || !strings.Contains(err.Error(), "outside chrono's range") {
		t.Fatalf("err = %v", err)
	}
	if got := f.list(); len(got) != 0 || f.prompter.n() != 0 {
		t.Fatalf("no notice: %+v", got)
	}
}

func TestALeapSecondNoticeAgesLikeChrono(t *testing.T) {
	base := time.Date(2016, 12, 31, 12, 35, 1, 0, time.UTC)
	for _, c := range []struct {
		ts   string
		now  time.Time
		want int64
	}{
		{"2016-12-31T12:34:60Z", base, 2},
		{"2016-12-31T23:59:60+08:00", time.Date(2016, 12, 31, 16, 0, 10, 0, time.UTC), 11},
		{"2016-12-31T12:34:60Z", time.Date(2017, 1, 5, 12, 35, 0, 0, time.UTC), 432001},
		{"2016-12-31T23:59:60Z", time.Date(2017, 1, 1, 0, 0, 5, 0, time.UTC), 5},
		{"2016-12-31T12:34:60Z", time.Date(2016, 12, 31, 12, 34, 58, 0, time.UTC), -2},
	} {
		if got, ok := secsSince(c.ts, c.now); !ok || got != c.want {
			t.Errorf("%s at %s: %d, want %d", c.ts, c.now.Format(time.RFC3339), got, c.want)
		}
	}
}

func TestALeapSecondNoticeExpiresWhenChronoSaysItIsPastTheWindow(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	if now.Hour() == 0 && now.Minute() < 3 {
		t.Skip("the leap label two minutes back would fall on the previous UTC day")
	}
	leap := now.Add(-2*time.Minute).Format("2006-01-02T15:04:") + "60Z"
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	at, _ := rstime.ParseRFC3339(leap)
	age := rstime.Time{Instant: time.Now()}.SecsSince(at)
	if v := f.deps.FollowupView(f.ctx, f.id, f.p.a, f.p.b, &f.t0, &leap, FollowCfg{WindowSec: age - 1}); v["state"] != "expired" {
		t.Fatalf("age %d, window %d: %v", age, age-1, v)
	}
}

func TestAMuseStopCorrectionFollowsOnlyItsOriginalRequest(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	f.turn(f.p.bc, f.p.brun, "in_flight", at(-2500*time.Millisecond), "")
	own := f.own("completed", -2*time.Second, ptrS("The complete response supersedes the initial text"))
	f.exec("UPDATE turns SET client_request_id=? WHERE id=?", "muse-stop-followup:"+f.t0+":"+own, own)
	other := f.own("completed", -time.Second, ptrS("Correction for another request"))
	f.exec("UPDATE turns SET client_request_id=? WHERE id=?", "muse-stop-followup:other-parent:"+other, other)
	f.own("completed", -500*time.Millisecond, ptrS("Unrelated response after new work"))
	cfg := FollowCfg{WindowSec: 7200, MergeSec: 0}
	scan, err := f.deps.followScan(f.ctx, f.id, f.p.a, f.p.b, f.t0)
	if err != nil || !scan.Ended || len(scan.Own) != 1 || scan.Own[0].ID != own {
		t.Fatalf("scan = %+v, err = %v", scan, err)
	}
	for range 2 {
		if err := f.deps.followup(f.ctx, f.id, cfg); err != nil {
			t.Fatal(err)
		}
	}
	notices := f.list()
	if len(notices) != 1 || !strings.Contains(notices[0].content, "The complete response") ||
		strings.Contains(notices[0].content, "another request") {
		t.Fatalf("notices = %+v", notices)
	}
}
