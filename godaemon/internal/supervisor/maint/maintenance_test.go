package maint

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func deps(s *db.CoreStore) Deps {
	return Deps{Store: s}
}

func approvedFor(t *testing.T, s *db.CoreStore, requester, purpose string) string {
	t.Helper()
	ctx := context.Background()
	out, err := store.CreateApproval(ctx, s, store.ApprovalRequest{Requester: requester, Purpose: purpose, Scope: "x"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DecideApprovalFrom(ctx, s, out.Approval.ID, "pending", "approved", "AGM", nil, nil); err != nil {
		t.Fatal(err)
	}
	return out.Approval.ID
}

func acquireReq(resource, owner, approval string) AcquireRequest {
	return AcquireRequest{Resource: resource, Owner: owner, ApprovalID: approval, TTLSecs: 300, RequireIdle: true}
}

func leaseFence(t *testing.T, out map[string]any) int64 {
	t.Helper()
	l, ok := out["lease"].(map[string]any)
	if !ok {
		t.Fatalf("no lease in %v", out)
	}
	return l["fence"].(int64)
}

func leaseToken(t *testing.T, out map[string]any) string {
	t.Helper()
	p, ok := out["lease_token"].(*string)
	if !ok || p == nil {
		t.Fatalf("no lease_token in %v", out)
	}
	return *p
}

func conflictReason(t *testing.T, err error) string {
	t.Helper()
	e, ok := err.(*Error)
	if !ok || e.Kind != "conflict" {
		t.Fatalf("want a conflict, got %v", err)
	}
	r, _ := e.Detail["reason"].(string)
	return r
}

func seedBotFor(t *testing.T, s *db.CoreStore, id string) {
	t.Helper()
	execSQL(t, s, "INSERT OR IGNORE INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", db.Now())
	execSQL(t, s, "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at) VALUES (?,'p',?,'claude','[]',0,1,?,?)",
		id, id, "tok-"+id, db.Now())
}

func TestACommitMustLookLikeACommit(t *testing.T) {
	for _, ok := range []string{"abc1234", "0123456789abcdef0123456789abcdef01234567", "ABCDEF1"} {
		if !ValidCommit(ok) {
			t.Errorf("%q should be a commit", ok)
		}
	}
	for _, bad := range []string{"", "abc", "main", "HEAD~1", "abc1234; rm -rf /", "abc1234\n", "../x", " abc1234", "g123456", strings.Repeat("a", 65)} {
		if ValidCommit(bad) {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestABrokenThresholdEnvFallsBackToTheDefault(t *testing.T) {
	cases := map[string]struct {
		raw  string
		set  bool
		want int64
	}{
		"unset":    {"", false, EscalateAfterMins},
		"zero":     {"0", true, EscalateAfterMins},
		"negative": {"-3", true, EscalateAfterMins},
		"garbage":  {"soon", true, EscalateAfterMins},
		"override": {"12", true, 12},
		"spaced":   {" 7 ", true, 7},
	}
	for name, c := range cases {
		if got := ParseEscalateMins(c.raw, c.set); got != c.want {
			t.Errorf("%s: got %d want %d", name, got, c.want)
		}
	}
}

func TestTheSameOwnerCannotReEnterAWindowItAlreadyHolds(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	a := approvedFor(t, s, "ops", "rebuild")
	b := approvedFor(t, s, "ops", "rebuild")
	first, err := d.Acquire(ctx, acquireReq("rebuild", "ops", a))
	if err != nil {
		t.Fatal(err)
	}
	fence := leaseFence(t, first)
	_, err = d.Acquire(ctx, acquireReq("rebuild", "ops", b))
	if got := conflictReason(t, err); got != "lease_held" {
		t.Fatalf("second acquire reason = %q", got)
	}
	l, err := store.LeaseByResource(ctx, s, "rebuild")
	if err != nil || l == nil || l.Fence != fence {
		t.Fatalf("fence moved: %+v err=%v", l, err)
	}
	ap, _ := store.ApprovalByID(ctx, s, b)
	if ap == nil || ap.Status != "approved" {
		t.Fatalf("the second approval must not be consumed: %+v", ap)
	}
}

func TestAnExpiredLeaseCannotBeRenewedAndAnOldTokenDiesWithIt(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	a := approvedFor(t, s, "ops", "rebuild")
	first, err := d.Acquire(ctx, acquireReq("rebuild", "ops", a))
	if err != nil {
		t.Fatal(err)
	}
	fence, token := leaseFence(t, first), leaseToken(t, first)
	execSQL(t, s, "UPDATE supervisor_leases SET expires_at=? WHERE resource='rebuild'", db.IsoIn(-5))
	if ok, err := store.RenewLease(ctx, s, "rebuild", "ops", fence, db.IsoIn(300)); err != nil || ok {
		t.Fatalf("an expired lease must not renew: ok=%v err=%v", ok, err)
	}
	b := approvedFor(t, s, "other", "rebuild")
	second, err := d.Acquire(ctx, acquireReq("rebuild", "other", b))
	if err != nil {
		t.Fatal(err)
	}
	if leaseFence(t, second) <= fence {
		t.Fatalf("the new holder must have a higher fence")
	}
	_, err = Release(ctx, d, "rebuild", "ops", fence, store.LeaseProof{Kind: store.LeaseProofToken, Token: token})
	if err == nil {
		t.Fatal("an old token must not release the next holder's lease")
	}
	cur, _ := store.LeaseByResource(ctx, s, "rebuild")
	if cur == nil || !cur.HeldAt(db.Now()) || deref(cur.Owner) != "other" {
		t.Fatalf("new holder must still hold: %+v", cur)
	}
}

func TestTheGateTellsNoWindowFromAWindowItCannotRead(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	if h, u := WindowHeldNow(ctx, s); h != nil || u != nil {
		t.Fatalf("no lease must mean no window: held=%v unreadable=%v", h, u)
	}
	a := approvedFor(t, s, "ops", "restart")
	if _, err := deps(s).Acquire(ctx, acquireReq("restart", "ops", a)); err != nil {
		t.Fatal(err)
	}
	h, u := WindowHeldNow(ctx, s)
	if h == nil || u != nil || h.Owner != "ops" || h.Resource != "restart" {
		t.Fatalf("a held restart window must fence: held=%+v unreadable=%+v", h, u)
	}
	det := HeldDetail(h, db.Now())
	if det["reason"] != "maintenance_window" || det["held_by"] != "ops" || det["sent"] != false {
		t.Fatalf("409 detail: %v", det)
	}
	execSQL(t, s, "UPDATE supervisor_leases SET expires_at='not a time' WHERE resource='restart'")
	h, u = WindowHeldNow(ctx, s)
	if h != nil || u == nil || u.Resource != "restart" {
		t.Fatalf("an unreadable expiry must fail closed: held=%+v unreadable=%+v", h, u)
	}
	ud := UnreadableDetail(u)
	if ud["reason"] != "maintenance_state_unavailable" || ud["sent"] != false || ud["retry_after_secs"] != ports.UnreadableRetrySecs {
		t.Fatalf("503 detail: %v", ud)
	}
}

func TestAnExpiredWindowStopsFencingByItself(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	a := approvedFor(t, s, "ops", "restart")
	if _, err := deps(s).Acquire(ctx, acquireReq("restart", "ops", a)); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "UPDATE supervisor_leases SET expires_at=? WHERE resource='restart'", db.IsoIn(-1))
	if h, u := WindowHeldNow(ctx, s); h != nil || u != nil {
		t.Fatalf("an expired window must stop fencing: held=%v unreadable=%v", h, u)
	}
}

func TestARetriedAcquireWithTheSameRequestIDGetsTheSameLeaseBack(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	a := approvedFor(t, s, "ops", "rebuild")
	rid := "req-retry"
	req := acquireReq("rebuild", "ops", a)
	req.RequestID = &rid
	first, err := d.Acquire(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := d.Acquire(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if again["replayed"] != true || leaseFence(t, again) != leaseFence(t, first) || leaseToken(t, again) != leaseToken(t, first) {
		t.Fatalf("a retry must get the same lease back: first=%v again=%v", first, again)
	}
}

func TestAnExpiredLeaseCannotBeRescuedByReplayingItsRequestID(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	a := approvedFor(t, s, "ops", "rebuild")
	rid := "req-expired"
	req := acquireReq("rebuild", "ops", a)
	req.RequestID = &rid
	if _, err := d.Acquire(ctx, req); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "UPDATE supervisor_leases SET expires_at=? WHERE resource='rebuild'", db.IsoIn(-5))
	_, err := d.Acquire(ctx, req)
	if got := conflictReason(t, err); got != "approval_already_used" {
		t.Fatalf("an expired lease must not be replayed: reason=%q err=%v", got, err)
	}
}

func TestARestartWindowMayOnlyIgnoreTheRequestersOwnBot(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	a := approvedFor(t, s, "ops", "restart")
	req := acquireReq("restart", "ops", a)
	req.Exclude = []string{"someone-else"}
	_, err := deps(s).Acquire(ctx, req)
	if got := conflictReason(t, err); got != "exclude_not_requester" {
		t.Fatalf("reason=%q err=%v", got, err)
	}
}

func TestSomeoneElsesApprovalDoesNotOpenMyWindow(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	a := approvedFor(t, s, "other", "rebuild")
	_, err := deps(s).Acquire(ctx, acquireReq("rebuild", "ops", a))
	if got := conflictReason(t, err); got != "approval_owner_mismatch" {
		t.Fatalf("reason=%q err=%v", got, err)
	}
}

func TestAWorkingBotBlocksTheWindowAndAnEmptyBoxIsSafe(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	out, err := d.Safety(ctx, nil, nil, nil)
	if err != nil || out["safe"] != true {
		t.Fatalf("an empty box must be safe: %v err=%v", out, err)
	}
	seedBotFor(t, s, "bot-w")
	execSQL(t, s, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('run-w','bot-w','running','working',?)", db.Now())
	a := approvedFor(t, s, "ops", "rebuild")
	_, err = d.Acquire(ctx, acquireReq("rebuild", "ops", a))
	if got := conflictReason(t, err); got != "not_idle" {
		t.Fatalf("a working bot must block: reason=%q err=%v", got, err)
	}
}
