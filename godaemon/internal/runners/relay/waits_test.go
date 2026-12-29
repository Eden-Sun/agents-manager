package relay

import (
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

func TestStuckPendingAlertsOnceAfterFifteenMinutes(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(false)
	id := f.request(p.a, p.b, "", "pending")
	f.exec("UPDATE relay_requests SET created_at=? WHERE id=?", at(-16*time.Minute), id)
	f.prompter.err = ports.NewLcConflict("busy", nil)
	f.deps.Sweep(f.ctx)
	if f.inbox.count("relay_request_stuck:"+id) != 1 {
		t.Fatal("stuck pending alerts once")
	}
	if a := f.str("SELECT alerted_at FROM relay_requests WHERE id=?", id); a == nil || *a == "" {
		t.Fatal("alerted_at marked")
	}
	if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "pending" {
		t.Fatal("stuck pending is not auto-failed")
	}
	f.deps.Sweep(f.ctx)
	if f.inbox.count("relay_request_stuck:"+id) != 1 {
		t.Fatal("second sweep does not alert again")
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
