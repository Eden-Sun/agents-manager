package policy

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func turnsOf(ids ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		m[id] = struct{}{}
	}
	return m
}

func TestTwoInterleavedBrokenTurnsNeverReachTheThreshold(t *testing.T) {
	var f RoleFault
	for i := 0; i < 5; i++ {
		NoteNotifyRound(&f, turnsOf("A", "B"), false)
	}
	if len(f.FailedTurns) != 2 {
		t.Fatalf("only two broken turns, got %d", len(f.FailedTurns))
	}
	if Reason(false, len(f.FailedTurns)) != nil {
		t.Fatal("below threshold")
	}
	NoteNotifyRound(&f, turnsOf("C"), false)
	if len(f.FailedTurns) != NotifyStallLimit {
		t.Fatalf("got %d", len(f.FailedTurns))
	}
}

func TestARoundWithAnyCompletedTurnResetsRegardlessOfOrder(t *testing.T) {
	var f RoleFault
	NoteNotifyRound(&f, turnsOf("A", "B"), false)
	NoteNotifyRound(&f, turnsOf("C"), true)
	if len(f.FailedTurns) != 0 {
		t.Fatal("a completed turn in the round means notify works")
	}
	NoteNotifyRound(&f, turnsOf(), false)
	if f.FailedTurns != nil {
		t.Fatal("empty round must not create a set")
	}
}

func TestNotifyStallingIsAFaultEvenWhenTheScreenCannotBeRead(t *testing.T) {
	var f RoleFault
	now := "2026-09-24T10:00:00Z"
	NoteNotifyRound(&f, turnsOf("t1", "t2"), false)
	f, _ = Advance(f, true, ProbeUnavailable, now)
	if f.Reason != nil {
		t.Fatal("below threshold")
	}
	NoteNotifyRound(&f, turnsOf("t3"), false)
	f, _ = Advance(f, true, ProbeUnavailable, now)
	if f.Reason == nil || *f.Reason != ReasonNotifyStalled {
		t.Fatalf("reason = %v", f.Reason)
	}
	if f.Since == nil {
		t.Fatal("must record when first seen")
	}
	NoteNotifyRound(&f, turnsOf(), true)
	f, _ = Advance(f, true, ProbeUnavailable, now)
	if !f.ProbeFailed {
		t.Fatal("screen still unreadable")
	}
	if f.Reason != nil {
		t.Fatalf("reason = %v after recovery", *f.Reason)
	}
}

func TestAConfiguredRoleWithoutAnActiveRunIsNotBlind(t *testing.T) {
	f, ok := Advance(RoleFault{}, true, ProbeLoggedIn, "now")
	if !ok || f.ProbeFailed || f.Reason != nil {
		t.Fatalf("no_run is not blind: %+v", f)
	}
}

func TestANeverSetUpRoleLeavesNoEntry(t *testing.T) {
	_, ok := Advance(RoleFault{}, false, ProbeLoggedOut, "now")
	if ok {
		t.Fatal("unconfigured role must be removed, not kept")
	}
}

func TestLoginProblemSurvivesAnUnreadableScreenOnlyWhileAlreadyFlagged(t *testing.T) {
	prev := RoleFault{Reason: Reason(true, 0), Since: sp("t1")}
	f, _ := Advance(prev, true, ProbeUnavailable, "t2")
	if f.Reason == nil || *f.Reason != ReasonNeedsLogin {
		t.Fatal("probe failure keeps the previous login verdict")
	}
	if f.Since == nil || *f.Since != "t1" {
		t.Fatal("unchanged reason keeps since")
	}
	f, _ = Advance(f, true, ProbeLoggedIn, "t3")
	if f.Reason != nil || f.Since != nil {
		t.Fatal("cleared reason clears since")
	}
}

func TestAnUnreadableHostIsNoEvidenceOfABlankQuota(t *testing.T) {
	if QuotaBlank(false, &quota.Quota{FiveHour: &quota.Window{UsedPct: 1}}) {
		t.Fatal("a window with a reading is not blank")
	}
	if !QuotaBlank(true, &quota.Quota{FiveHour: &quota.Window{UsedPct: 1}}) {
		t.Fatal("stale reading counts as blank")
	}
	if !QuotaBlank(false, nil) {
		t.Fatal("missing key counts as blank")
	}
	if !QuotaBlank(false, &quota.Quota{}) {
		t.Fatal("no windows counts as blank")
	}
}

func TestPatrolAndResponderAreWatched(t *testing.T) {
	if !IsWatched("responder") || !IsWatched("patrol") || IsWatched("some-bot") {
		t.Fatal("watched roles")
	}
}
