package relay

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestConflictWaitRecordsReasonWithoutCountingAttempt(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.prompter.err = ports.NewLcConflict("busy", nil)
	f.deps.Sweep(f.ctx)
	if f.int64("SELECT attempts FROM relay_requests WHERE id=?", id) != 0 {
		t.Fatal("conflict does not count as an attempt")
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "pending" {
		t.Fatal("conflict keeps the request pending")
	}
	if e := f.str("SELECT error FROM relay_requests WHERE id=?", id); e == nil || !strings.Contains(*e, "delivery conflict") {
		t.Fatalf("wait reason recorded: %v", e)
	}
	if f.inbox.count("relay_request_stuck:"+id) != 0 {
		t.Fatal("fresh request does not alert yet")
	}
}

func TestNotRunningWaitRecordsReason(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.exec("UPDATE runs SET state='exited' WHERE id=?", p.brun)
	f.deps.Sweep(f.ctx)
	if e := f.str("SELECT error FROM relay_requests WHERE id=?", id); e == nil || *e != "target bot not running" {
		t.Fatalf("wait reason recorded: %v", e)
	}
	if f.int64("SELECT attempts FROM relay_requests WHERE id=?", id) != 0 {
		t.Fatal("not-running does not count as an attempt")
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "pending" {
		t.Fatal("not-running keeps the request pending")
	}
}

func stuckNoticeCalls(f *reqFx, id string) []promptCall {
	f.prompter.mu.Lock()
	defer f.prompter.mu.Unlock()
	var out []promptCall
	for _, c := range f.prompter.calls {
		if c.Key == "relay-request-stuck:"+id {
			out = append(out, c)
		}
	}
	return out
}

func TestStuckPendingAlertsOnceAfterFifteenMinutes(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.exec("UPDATE relay_requests SET created_at=? WHERE id=?", at(-16*time.Minute), id)
	f.prompter.err = ports.NewLcConflict("busy", nil)
	f.prompter.hasNoticeErr = true
	f.deps.Sweep(f.ctx)
	if f.inbox.count("relay_request_stuck:"+id) != 1 {
		t.Fatal("stuck pending alerts once")
	}
	calls := stuckNoticeCalls(f, id)
	if len(calls) != 1 {
		t.Fatalf("dispatcher stuck notice queued once, got %d", len(calls))
	}
	if calls[0].Bot != p.a || !calls[0].Src.DaemonNotice {
		t.Fatal("stuck notice goes to the dispatcher as a daemon notice")
	}
	if !strings.Contains(calls[0].Text, id) || !strings.Contains(calls[0].Text, "delivery conflict") || !strings.Contains(calls[0].Text, "16 分鐘") {
		t.Fatalf("stuck notice text: %q", calls[0].Text)
	}
	if !strings.HasPrefix(calls[0].Text, "[daemon ") || !strings.Contains(calls[0].Text, "不用回覆 daemon") {
		t.Fatalf("stuck notice needs the daemon prefix and standard ending: %q", calls[0].Text)
	}
	if a := f.str("SELECT alerted_at FROM relay_requests WHERE id=?", id); a == nil || *a == "" {
		t.Fatal("alerted_at marked")
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "pending" {
		t.Fatal("stuck pending is not auto-failed")
	}
	f.deps.Sweep(f.ctx)
	if f.inbox.count("relay_request_stuck:"+id) != 1 || len(stuckNoticeCalls(f, id)) != 1 {
		t.Fatal("second sweep does not alert again")
	}
}

func TestStuckNoticeRetriesNextSweepWhenDispatcherBusy(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.exec("UPDATE relay_requests SET created_at=? WHERE id=?", at(-16*time.Minute), id)
	f.prompter.err = ports.NewLcConflict("busy", nil)
	f.prompter.hasNoticeErr = true
	f.prompter.noticeErr = ports.NewLcConflict("queue_slot_taken", nil)
	f.deps.Sweep(f.ctx)
	if a := f.str("SELECT alerted_at FROM relay_requests WHERE id=?", id); a != nil && *a != "" {
		t.Fatal("refused stuck notice must not mark the request alerted")
	}
	if len(stuckNoticeCalls(f, id)) != 1 {
		t.Fatalf("one refused attempt, got %d", len(stuckNoticeCalls(f, id)))
	}
	if f.inbox.count("relay_request_stuck:"+id) != 1 {
		t.Fatal("ops alert fired once")
	}
	f.prompter.noticeErr = nil
	f.deps.Sweep(f.ctx)
	if len(stuckNoticeCalls(f, id)) != 2 {
		t.Fatalf("retry queued the notice, got %d calls", len(stuckNoticeCalls(f, id)))
	}
	if a := f.str("SELECT alerted_at FROM relay_requests WHERE id=?", id); a == nil || *a == "" {
		t.Fatal("alerted marked after the retry lands")
	}
	if f.inbox.count("relay_request_stuck:"+id) != 1 {
		t.Fatal("ops alert still fired only once")
	}
}

func TestAttachClearsAlertedAtAndWaitReason(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.exec("UPDATE relay_requests SET created_at=? WHERE id=?", at(-16*time.Minute), id)
	f.prompter.err = ports.NewLcConflict("busy", nil)
	f.prompter.hasNoticeErr = true
	f.deps.Sweep(f.ctx)
	if a := f.str("SELECT alerted_at FROM relay_requests WHERE id=?", id); a == nil || *a == "" {
		t.Fatal("stuck alert fired first")
	}
	f.prompter.err = nil
	f.prompter.hasNoticeErr = false
	f.deps.Sweep(f.ctx)
	if turn := f.str("SELECT to_turn_id FROM relay_requests WHERE id=?", id); turn == nil || *turn == "" {
		t.Fatal("turn attached on the next sweep")
	}
	if a := f.str("SELECT alerted_at FROM relay_requests WHERE id=?", id); a != nil && *a != "" {
		t.Fatalf("attach clears alerted_at, got %q", *a)
	}
	if e := f.str("SELECT error FROM relay_requests WHERE id=?", id); e != nil && *e != "" {
		t.Fatalf("attach clears the wait reason, got %q", *e)
	}
}

func TestStuckNoticeTurnDoesNotEndUpstreamFollowup(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	stuck := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,queue_class,created_at,completed_at) VALUES(?,?,?,'web','completed','ok','relay-request-stuck:other-req','daemon',?,?)", stuck, f.p.bc, f.p.brun, at(-2*time.Second), at(-2*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES(?,?,?,'user','[daemon 派工卡住通知，不是新請求] request_id=other','web',?,?)", db.NewULID(), f.p.bc, stuck, f.p.b, at(-2*time.Second))
	f.own("completed", -1*time.Second, ptrS("ALPHA reply"))
	if err := f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200, MergeSec: 0}); err != nil {
		t.Fatal(err)
	}
	if len(f.list()) != 1 {
		t.Fatal("stuck notice turn in the target conversation must not end the upstream follow-up chain")
	}
}

func TestStuckAlertedRequestLaterFailureStillNotifies(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.exec("UPDATE relay_requests SET created_at=? WHERE id=?", at(-16*time.Minute), id)
	f.prompter.err = ports.NewLcConflict("busy", nil)
	f.prompter.hasNoticeErr = true
	f.deps.Sweep(f.ctx)
	if a := f.str("SELECT alerted_at FROM relay_requests WHERE id=?", id); a == nil || *a == "" {
		t.Fatal("stuck alert fired first")
	}
	f.prompter.err = &ports.LcError{Kind: ports.LcForbidden, Message: "denied"}
	f.prompter.hasNoticeErr = false
	f.deps.Sweep(f.ctx)
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "failed" {
		t.Fatal("permanent error fails the request")
	}
	if a := f.str("SELECT alerted_at FROM relay_requests WHERE id=?", id); a != nil && *a != "" {
		t.Fatalf("failure clears the stuck marker, got %q", *a)
	}
	f.prompter.err = nil
	for _, st := range []string{"in_flight", "completed"} {
		f.exec("UPDATE turns SET status=?,delivery='ok',delivery_verified=1 WHERE conversation_id=? AND client_request_id=?", st, p.ac, "relay-request-stuck:"+id)
	}
	f.deps.Sweep(f.ctx)
	if f.notices(p.ac) < 1 {
		t.Fatal("failure notice still reaches the dispatcher")
	}
}

func TestKeepWarmTurnDoesNotEndFollowup(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	kw := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,queue_class,created_at,completed_at) VALUES(?,?,?,'web','completed','ok','keep-warm:123','user',?,?)", kw, f.p.bc, f.p.brun, at(-2*time.Second), at(-2*time.Second))
	f.own("completed", -1*time.Second, ptrS("ALPHA reply"))
	if err := f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200, MergeSec: 0}); err != nil {
		t.Fatal(err)
	}
	if len(f.list()) != 1 {
		t.Fatal("keep-warm turn must not end the followup window")
	}
}

func TestSecondRequestTurnIsNotFirstRequestsFollowup(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	secondReq := db.NewULID()
	turn2 := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,queue_class,created_at,completed_at) VALUES(?,?,?,'web','completed','ok',?,'relay',?,?)", turn2, f.p.bc, f.p.brun, "relay-request:"+secondReq, at(-2*time.Second), at(-2*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,relay_unverified,created_at) VALUES(?,?,?,'user','第二個請求','web',?,0,?)", db.NewULID(), f.p.bc, turn2, f.p.a, at(-2*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant','second answer','hook',?)", db.NewULID(), f.p.bc, turn2, at(-1*time.Second))
	f.own("completed", -1*time.Second, ptrS("ALPHA reply"))
	if err := f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200, MergeSec: 0}); err != nil {
		t.Fatal(err)
	}
	if len(f.list()) != 0 {
		t.Fatalf("second request must not become a follow-up of the first: %v", f.list())
	}
}

func TestMixedSenderAmendmentIsNotForwarded(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	other := f.bot("y", "claude")
	amend := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,queue_class,created_at,completed_at) VALUES(?,?,?,'web','completed','ok','plain-amend','relay',?,?)", amend, f.p.bc, f.p.brun, at(-2*time.Second), at(-2*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,relay_unverified,created_at) VALUES(?,?,?,'user','我的補充','web',?,0,?)", db.NewULID(), f.p.bc, amend, f.p.a, at(-2*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,relay_unverified,created_at) VALUES(?,?,?,'user','別人的話','web',?,0,?)", db.NewULID(), f.p.bc, amend, other, at(-2*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant','mixed reply','hook',?)", db.NewULID(), f.p.bc, amend, at(-1*time.Second))
	if err := f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200, MergeSec: 0}); err != nil {
		t.Fatal(err)
	}
	if len(f.list()) != 0 {
		t.Fatal("mixed-sender turn must not be forwarded as a follow-up")
	}
}

func TestSameSenderAmendmentContinuesFollowup(t *testing.T) {
	t.Parallel()
	f := newFollowFx(t, -5*time.Second, -3*time.Second)
	amend := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,queue_class,created_at,completed_at) VALUES(?,?,?,'web','completed','ok','plain-amend','relay',?,?)", amend, f.p.bc, f.p.brun, at(-2*time.Second), at(-2*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,relay_unverified,created_at) VALUES(?,?,?,'user','補充說明','web',?,0,?)", db.NewULID(), f.p.bc, amend, f.p.a, at(-2*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant','amendment reply','hook',?)", db.NewULID(), f.p.bc, amend, at(-1*time.Second))
	f.own("completed", -1*time.Second, ptrS("ALPHA reply"))
	if err := f.deps.followup(f.ctx, f.id, FollowCfg{WindowSec: 7200, MergeSec: 0}); err != nil {
		t.Fatal(err)
	}
	if len(f.list()) != 1 {
		t.Fatalf("same-sender amendment continues the chain: %d notices", len(f.list()))
	}

	g := newFollowFx(t, -5*time.Second, -3*time.Second)
	otherID := g.bot("y", "claude")
	amend2 := db.NewULID()
	g.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,queue_class,created_at,completed_at) VALUES(?,?,?,'web','completed','ok','plain-amend','relay',?,?)", amend2, g.p.bc, g.p.brun, at(-2*time.Second), at(-2*time.Second))
	g.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,relay_unverified,created_at) VALUES(?,?,?,'user','別人的補充','web',?,0,?)", db.NewULID(), g.p.bc, amend2, otherID, at(-2*time.Second))
	g.own("completed", -1*time.Second, ptrS("ALPHA reply"))
	if err := g.deps.followup(g.ctx, g.id, FollowCfg{WindowSec: 7200, MergeSec: 0}); err != nil {
		t.Fatal(err)
	}
	if len(g.list()) != 0 {
		t.Fatal("another sender's amendment still ends the window")
	}
}

func longNoticeCalls(f *reqFx, id string, tier int) []promptCall {
	f.prompter.mu.Lock()
	defer f.prompter.mu.Unlock()
	var out []promptCall
	key := "relay-request-long:" + id + ":" + string(rune('0'+tier))
	for _, c := range f.prompter.calls {
		if c.Key == key {
			out = append(out, c)
		}
	}
	return out
}

func longRunningFx(t *testing.T, turnAge time.Duration, turnStatus string) (*reqFx, pair, string) {
	t.Helper()
	t.Setenv("AM_RELAY_LONG_RUNNING_SEC", "60")
	f := newReqFx(t)
	p := f.pair(false)
	turn := f.turn(p.bc, p.brun, turnStatus, at(-turnAge), "")
	f.exec("UPDATE turns SET delivery_verified=1 WHERE id=?", turn)
	id := f.request(p.a, p.b, turn, "delivered")
	return f, p, id
}

func TestLongRunningTier1FiresOnceAtThreshold(t *testing.T) {
	f, p, id := longRunningFx(t, 61*time.Second, "in_flight")
	f.deps.Sweep(f.ctx)
	calls := longNoticeCalls(f, id, 1)
	if len(calls) != 1 {
		t.Fatalf("tier1 notice queued once, got %d", len(calls))
	}
	if calls[0].Bot != p.a || !calls[0].Src.DaemonNotice {
		t.Fatal("long-running notice goes to the dispatcher as a daemon notice")
	}
	if !strings.Contains(calls[0].Text, id) || !strings.Contains(calls[0].Text, "1 分鐘") {
		t.Fatalf("long-running notice text: %q", calls[0].Text)
	}
	if !strings.Contains(calls[0].Text, "agm requests --open") || strings.Contains(calls[0].Text, "herdr agent read") {
		t.Fatalf("without an agent_name the notice falls back to agm requests --open, got %q", calls[0].Text)
	}
	if !strings.HasPrefix(calls[0].Text, "[daemon ") || !strings.Contains(calls[0].Text, "不用回覆 daemon") {
		t.Fatalf("long-running notice needs the daemon prefix and standard ending: %q", calls[0].Text)
	}
	if f.inbox.count("relay_request_long_running:1:"+id) != 1 {
		t.Fatal("tier1 ops alert fired once")
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "delivered" {
		t.Fatal("long-running notice does not change the request state")
	}
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 1 || f.inbox.count("relay_request_long_running:1:"+id) != 1 {
		t.Fatal("second sweep does not resend tier1")
	}
}

func TestLongRunningBeforeThresholdSendsNothing(t *testing.T) {
	f, _, id := longRunningFx(t, 30*time.Second, "in_flight")
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 0 || len(longNoticeCalls(f, id, 2)) != 0 {
		t.Fatal("below threshold sends nothing")
	}
	if f.inbox.count("relay_request_long_running:1:"+id) != 0 {
		t.Fatal("below threshold does not alert")
	}
}

func TestLongRunningTier2AtDoubleThresholdNoTier3(t *testing.T) {
	f, p, id := longRunningFx(t, 121*time.Second, "in_flight")
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 0 {
		t.Fatal("first seen past twice the threshold sends only the highest tier due")
	}
	if len(longNoticeCalls(f, id, 2)) != 1 {
		t.Fatal("tier2 notice queued once")
	}
	if f.inbox.count("relay_request_long_running:2:"+id) != 1 || f.inbox.count("relay_request_long_running:1:"+id) != 0 {
		t.Fatal("only the tier2 ops alert fired")
	}
	f.exec("UPDATE turns SET status='in_flight' WHERE conversation_id=? AND client_request_id=?", p.ac, "relay-request-long:"+id+":2")
	f.exec("UPDATE turns SET created_at=? WHERE id IN (SELECT to_turn_id FROM relay_requests WHERE id=?)", at(-10*time.Minute), id)
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 0 || len(longNoticeCalls(f, id, 2)) != 1 {
		t.Fatal("no resend, no tier1 after tier2, and no tier3")
	}
}

func TestLongRunningTier1ThenTier2OnSchedule(t *testing.T) {
	f, p, id := longRunningFx(t, 61*time.Second, "in_flight")
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 1 || len(longNoticeCalls(f, id, 2)) != 0 {
		t.Fatal("tier1 fires at the threshold")
	}
	f.exec("UPDATE turns SET status='in_flight' WHERE conversation_id=? AND client_request_id=?", p.ac, "relay-request-long:"+id+":1")
	f.exec("UPDATE turns SET created_at=? WHERE id IN (SELECT to_turn_id FROM relay_requests WHERE id=?)", at(-121*time.Second), id)
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 1 || len(longNoticeCalls(f, id, 2)) != 1 {
		t.Fatal("tier2 fires at twice the threshold after tier1")
	}
}

func TestLongRunningCountsFromDeliveryNotCreation(t *testing.T) {
	t.Setenv("AM_RELAY_LONG_RUNNING_SEC", "60")
	f := newReqFx(t)
	p := f.pair(false)
	turn := f.turn(p.bc, p.brun, "in_flight", at(-121*time.Second), "")
	f.exec("UPDATE turns SET delivery_verified=1, delivered_at=? WHERE id=?", at(-10*time.Second), turn)
	id := f.request(p.a, p.b, turn, "delivered")
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 0 || len(longNoticeCalls(f, id, 2)) != 0 {
		t.Fatal("long queue wait before delivery does not count toward the threshold")
	}
	if f.inbox.count("relay_request_long_running:1:"+id) != 0 || f.inbox.count("relay_request_long_running:2:"+id) != 0 {
		t.Fatal("no ops alert before the run itself passes the threshold")
	}
}

func TestLongRunningNoticeUsesAgentNameForHerdrRead(t *testing.T) {
	f, p, id := longRunningFx(t, 61*time.Second, "in_flight")
	f.exec("UPDATE runs SET agent_name='am-target-herdr' WHERE id=?", p.brun)
	f.deps.Sweep(f.ctx)
	calls := longNoticeCalls(f, id, 1)
	if len(calls) != 1 {
		t.Fatalf("tier1 notice queued once, got %d", len(calls))
	}
	if !strings.Contains(calls[0].Text, "herdr agent read am-target-herdr --lines 200") {
		t.Fatalf("notice uses the run agent_name, got %q", calls[0].Text)
	}
}

func TestLongRunningCompletedTurnSendsNothing(t *testing.T) {
	f, p, id := longRunningFx(t, 121*time.Second, "completed")
	f.exec("UPDATE turns SET completed_at=? WHERE conversation_id=?", at(-1*time.Second), p.bc)
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 0 || len(longNoticeCalls(f, id, 2)) != 0 {
		t.Fatal("completed turn sends nothing")
	}
}

func TestLongRunningPendingStateSendsNothing(t *testing.T) {
	t.Setenv("AM_RELAY_LONG_RUNNING_SEC", "60")
	f := newReqFx(t)
	p := f.pair(false)
	turn := f.turn(p.bc, p.brun, "in_flight", at(-121*time.Second), "")
	f.exec("UPDATE turns SET delivery_verified=0 WHERE id=?", turn)
	id := f.request(p.a, p.b, turn, "pending")
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 0 || len(longNoticeCalls(f, id, 2)) != 0 {
		t.Fatal("pending (not delivered) sends nothing")
	}
}

func TestLongRunningNoticeRetriesWhenDispatcherBusy(t *testing.T) {
	f, _, id := longRunningFx(t, 61*time.Second, "in_flight")
	f.prompter.hasNoticeErr = true
	f.prompter.noticeErr = ports.NewLcConflict("queue_slot_taken", nil)
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 1 {
		t.Fatal("one refused attempt")
	}
	if f.inbox.count("relay_request_long_running:1:"+id) != 1 {
		t.Fatal("ops alert fired once before the refusal")
	}
	f.prompter.noticeErr = nil
	f.deps.Sweep(f.ctx)
	if len(longNoticeCalls(f, id, 1)) != 2 {
		t.Fatalf("retry queued the notice, got %d calls", len(longNoticeCalls(f, id, 1)))
	}
	if f.inbox.count("relay_request_long_running:1:"+id) != 1 {
		t.Fatal("ops alert still fired only once")
	}
}

type skipSpy struct {
	to      string
	skipped []string
}

func (s *skipSpy) ClaimTarget(context.Context, string, string, string) (*string, error) {
	return &s.to, nil
}

func (s *skipSpy) SkipRefused(request, bot string) {
	s.skipped = append(s.skipped, request+"/"+bot)
}

func TestARefusedWaitingClusterRequestReportsTheBot(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.exec("UPDATE relay_requests SET cluster='auto:cheap' WHERE id=?", id)
	spy := &skipSpy{to: p.b}
	f.deps.Clusters = spy
	f.prompter.err = ports.NewLcConflict("needs_login", nil)
	f.deps.Sweep(f.ctx)
	if len(spy.skipped) != 1 || spy.skipped[0] != id+"/"+p.b {
		t.Fatal(spy.skipped)
	}
}
