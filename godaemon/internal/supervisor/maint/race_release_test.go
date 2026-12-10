package maint

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func armRace(t *testing.T, point, key string, f func()) {
	t.Helper()
	prev := RacePoint
	RacePoint = func(p, k string) {
		if p == point && k == key {
			f()
		}
	}
	t.Cleanup(func() { RacePoint = prev })
}

func TestReleasingAnOldLeaseDoesNotConsumeTheNextHoldersApproval(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	firstApproval := approvedFor(t, s, "ops", "rebuild")
	nextApproval := approvedFor(t, s, "ops", "rebuild")
	first, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "ops", ApprovalID: &firstApproval, ExpiresAt: db.IsoIn(300), Detail: map[string]any{}})
	if err != nil || first == nil {
		t.Fatalf("first lease: %v %v", first, err)
	}
	token := *first.LeaseToken
	armRace(t, "lease_release_after_mark", token, func() {
		replacement, err := store.AcquireLease(ctx, s, store.AcquireLeaseRequest{Resource: "rebuild", Owner: "ops", ApprovalID: &nextApproval, ExpiresAt: db.IsoIn(300), Detail: map[string]any{}})
		if err != nil || replacement == nil {
			t.Errorf("the released slot accepts a new, separately approved lease: %v %v", replacement, err)
		}
	})

	ok, err := Release(ctx, deps(s), "rebuild", "ops", first.Fence, store.LeaseProof{Kind: store.LeaseProofToken, Token: token})
	if err != nil || !ok {
		t.Fatalf("release: ok=%v err=%v", ok, err)
	}
	cur, err := store.LeaseByResource(ctx, s, "rebuild")
	if err != nil || cur == nil {
		t.Fatal(err)
	}
	if deref(cur.ApprovalID) != nextApproval {
		t.Fatalf("current approval = %v, want %s", cur.ApprovalID, nextApproval)
	}
	if cur.ReleasedAt != nil {
		t.Fatal("the new holder remains active")
	}
	if got := mustApproval(t, s, nextApproval).Status; got != "approved" {
		t.Fatalf("releasing fence %d must not consume the replacement's approval: %s", first.Fence, got)
	}
}

func TestAnArmedReleaseActionFiresOnlyForItsOwnLeaseToken(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	d := deps(s)
	otherFired, ownFired := false, false
	var ownToken string
	prev := RacePoint
	RacePoint = func(p, k string) {
		if p != "lease_release_after_mark" {
			return
		}
		switch k {
		case "someone-elses-token":
			otherFired = true
		case ownToken:
			if ownToken != "" {
				ownFired = true
			}
		}
	}
	t.Cleanup(func() { RacePoint = prev })

	a := approvedFor(t, s, "ops", "rebuild")
	first, err := d.Acquire(ctx, acquireReq("rebuild", "ops", a))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := Release(ctx, d, "rebuild", "ops", leaseFence(t, first), store.LeaseProof{Kind: store.LeaseProofToken, Token: leaseToken(t, first)}); err != nil || !ok {
		t.Fatalf("release: ok=%v err=%v", ok, err)
	}
	if otherFired {
		t.Fatal("an action armed on another lease's token must not fire on this release")
	}

	b := approvedFor(t, s, "ops", "rebuild")
	second, err := d.Acquire(ctx, acquireReq("rebuild", "ops", b))
	if err != nil {
		t.Fatal(err)
	}
	ownToken = leaseToken(t, second)
	if ok, err := Release(ctx, d, "rebuild", "ops", leaseFence(t, second), store.LeaseProof{Kind: store.LeaseProofToken, Token: ownToken}); err != nil || !ok {
		t.Fatalf("release: ok=%v err=%v", ok, err)
	}
	if !ownFired {
		t.Fatal("an action armed on its own token must fire")
	}
	if otherFired {
		t.Fatal("the other token's action still must not fire")
	}
}

func TestNrRelayRequesterNamesAreNeverIdentityEvidence(t *testing.T) {
	s := shadowStore(t, "")
	ctx := context.Background()
	seedBotFor(t, s, "b-old")
	execSQL(t, s, "UPDATE bots SET name='old-requester' WHERE id='b-old'")
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-old','b-old','running','idle',?)", db.Now())
	try := func(owner string) *string {
		t.Helper()
		got, err := TryRequesterBotID(ctx, s, owner)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := try("old-requester"); got != nil {
		t.Fatalf("a name is not an identity: %v", *got)
	}
	execSQL(t, s, "UPDATE bots SET name='renamed' WHERE id='b-old'")
	seedBotFor(t, s, "b-new")
	execSQL(t, s, "UPDATE bots SET name='old-requester' WHERE id='b-new'")
	if got := try("old-requester"); got != nil {
		t.Fatalf("a reused name is not an identity: %v", *got)
	}
	if got := try("b-old"); deref(got) != "b-old" {
		t.Fatalf("the bot id resolves: %v", got)
	}
	if got := try("agent"); got != nil {
		t.Fatalf("an agent label is not an identity: %v", *got)
	}
}
