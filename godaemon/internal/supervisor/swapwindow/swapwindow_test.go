package swapwindow

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const actor = "service(daemon-swap)"

func exec(t *testing.T, s *db.CoreStore, q string, args ...any) {
	t.Helper()
	if err := s.Write(context.Background(), func(c db.CoreConn) error {
		_, err := c.ExecContext(context.Background(), q, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func approval(t *testing.T, s *db.CoreStore, id string) store.Approval {
	t.Helper()
	a, err := store.ApprovalByID(context.Background(), s, id)
	if err != nil || a == nil {
		t.Fatal(err)
	}
	return *a
}

func since(t *testing.T, s *db.CoreStore, id string) string {
	w, _ := approval(t, s, id).WaitingSince()
	return w
}

func approvalFor(t *testing.T, s *db.CoreStore, commit string) string {
	t.Helper()
	id, err := ApprovalFor(context.Background(), s, "ops", commit, actor, "0000000running")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func consume(t *testing.T, s *db.CoreStore, id, why string, agoSecs int64) string {
	t.Helper()
	old := db.IsoIn(-31 * 60)
	exec(t, s, "UPDATE supervisor_approvals SET decided_at=? WHERE id=?", old, id)
	if d, err := store.DecideApprovalFrom(context.Background(), s, id, "approved", "consumed", "ops", &why, nil); err != nil || d == nil {
		t.Fatal(err)
	}
	exec(t, s, "UPDATE supervisor_approvals SET updated_at=? WHERE id=?", db.IsoIn(-agoSecs), id)
	return old
}

func TestOnlyAWindowGivenBackByItsHolderCarriesTheWaitIntoTheNextApproval(t *testing.T) {
	s, _ := testdb.ShadowStore(t, "")
	a := approvalFor(t, s, "aaaaaaa1")
	old := consume(t, s, a, maint.ReleasedReason, 60)
	b := approvalFor(t, s, "aaaaaaa1")
	if since(t, s, b) != old {
		t.Fatal("持有人交還：接續")
	}
	consume(t, s, b, maint.ReleasedReason, 60)
	c := approvalFor(t, s, "bbbbbbb2")
	if since(t, s, c) != old {
		t.Fatal("換 commit 也接續")
	}
	consume(t, s, c, maint.ForceReleasedReason, 60)
	d := approvalFor(t, s, "bbbbbbb2")
	if since(t, s, d) == old {
		t.Fatal("強制收掉的不接續")
	}
	oldD := consume(t, s, d, maint.ReleasedReason, DeployStaleSecs+60)
	f := approvalFor(t, s, "bbbbbbb2")
	if since(t, s, f) == oldD {
		t.Fatal("太久以前交還的不接續")
	}
}

func TestAWindowGivenBackAfterTheSwapLandedDoesNotCarry(t *testing.T) {
	s, _ := testdb.ShadowStore(t, "")
	a := approvalFor(t, s, "aaaaaaa1")
	old := consume(t, s, a, maint.ReleasedReason, 60)
	id, err := ApprovalFor(context.Background(), s, "ops", "aaaaaaa1", actor, "aaaaaaa1ffff")
	if err != nil {
		t.Fatal(err)
	}
	if since(t, s, id) == old {
		t.Fatal("線上已是那個 commit：換成了之後才交還的不接續")
	}
}

func TestAnApprovalSomeoneElseGrantedIsNeverReusedOrSuperseded(t *testing.T) {
	s, _ := testdb.ShadowStore(t, "")
	ctx := context.Background()
	commit, exp := "aaaaaaa1", db.IsoIn(3600)
	theirs, err := store.CreateApproval(ctx, s, store.ApprovalRequest{Requester: "ops", Purpose: "restart", Scope: "AGM 核的", TargetCommit: &commit, ExpiresAt: &exp, RequesterUnverified: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DecideApprovalFrom(ctx, s, theirs.Approval.ID, "pending", "approved", "AGM", nil, nil); err != nil {
		t.Fatal(err)
	}
	mine := approvalFor(t, s, "bbbbbbb2")
	if mine == theirs.Approval.ID || approval(t, s, theirs.Approval.ID).Status != "approved" {
		t.Fatal("AGM 核的那張原封不動")
	}
	same := approvalFor(t, s, "aaaaaaa1")
	if same == theirs.Approval.ID || approval(t, s, theirs.Approval.ID).Status != "approved" {
		t.Fatal("同 commit 也不沿用別人核的")
	}
	if approvalFor(t, s, "aaaaaaa1") != same {
		t.Fatal("自己的同 commit 活核准要沿用")
	}
	next := approvalFor(t, s, "ccccccc3")
	if next == same || approval(t, s, same).Status != "superseded" || approval(t, s, theirs.Approval.ID).Status != "approved" {
		t.Fatal("換 commit 取代自己的，不動 AGM 的")
	}
}

func TestKeepAfterAndHeldByApproval(t *testing.T) {
	cases := []struct {
		err  error
		keep bool
	}{
		{&maint.Error{Kind: "conflict", Detail: map[string]any{"reason": "not_idle"}}, true},
		{&maint.Error{Kind: "conflict", Detail: map[string]any{"detail": map[string]any{"reason": "not_idle"}}}, true},
		{&maint.Error{Kind: "conflict", Detail: map[string]any{"reason": "lease_held"}}, false},
		{&maint.Error{Kind: "upstream"}, true},
		{&maint.Error{Kind: "unavailable"}, true},
		{&maint.Error{Kind: "bad"}, false},
		{errors.New("x"), false},
	}
	for i, c := range cases {
		if KeepAfter(c.err) != c.keep {
			t.Fatalf("case %d", i)
		}
	}
	held := &maint.Error{Kind: "conflict", Detail: map[string]any{"reason": "lease_held", "lease": map[string]any{"held": true, "approval_id": "A"}}}
	if !HeldByApproval(held, "A") || HeldByApproval(held, "B") {
		t.Fatal("同一張核准握著的才算")
	}
	lease := store.Lease{ApprovalID: &[]string{"A"}[0]}.ToJSON(db.Now())
	lease["held"] = true
	if !HeldByApproval(&maint.Error{Kind: "conflict", Detail: map[string]any{"reason": "lease_held", "lease": lease}}, "A") {
		t.Fatal("store.Lease.ToJSON 的 approval_id 是 *string，也要認得")
	}
	if HeldByApproval(&maint.Error{Kind: "conflict", Detail: map[string]any{"reason": "lease_held", "lease": map[string]any{"held": false, "approval_id": "A"}}}, "A") {
		t.Fatal("沒握著不算")
	}
}

func TestOnlyAConsumedApprovalCountsAsGivenBack(t *testing.T) {
	s, _ := testdb.ShadowStore(t, "")
	a := approvalFor(t, s, "aaaaaaa1")
	old := db.IsoIn(-31 * 60)
	exec(t, s, "UPDATE supervisor_approvals SET status='revoked', reason=?, decided_at=?, updated_at=? WHERE id=?", maint.ReleasedReason, old, db.IsoIn(-60), a)
	if since(t, s, approvalFor(t, s, "aaaaaaa1")) == old {
		t.Fatal("撤銷的不是交還：不接續")
	}
}

func TestALiveApprovalIsSupersededWithoutLookingAtAnOlderGiveBack(t *testing.T) {
	s, _ := testdb.ShadowStore(t, "")
	ctx := context.Background()
	live := approvalFor(t, s, "aaaaaaa1")
	commit, exp, reason := "bbbbbbb2", db.IsoIn(3600), "x"
	b, err := store.CreateApproval(ctx, s, store.ApprovalRequest{Requester: "ops", Purpose: "restart", Scope: "b", TargetCommit: &commit, ExpiresAt: &exp, RequesterUnverified: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DecideApprovalFrom(ctx, s, b.Approval.ID, "pending", "approved", actor, &reason, nil); err != nil {
		t.Fatal(err)
	}
	given := consume(t, s, b.Approval.ID, maint.ReleasedReason, 60)
	liveSince := since(t, s, live)
	next := approvalFor(t, s, "ccccccc3")
	if got := since(t, s, next); got != liveSince || got == given {
		t.Fatalf("有活的自動核准就接它的等待，不看更舊的交還：got %s live %s given %s", got, liveSince, given)
	}
	if approval(t, s, live).Status != "superseded" {
		t.Fatal("活的那張被取代")
	}
}
