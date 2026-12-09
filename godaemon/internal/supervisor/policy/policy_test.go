package policy

import (
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	pNOW        = "2026-09-11T06:30:00Z"
	pEARLIER    = "2026-09-11T06:00:00Z"
	pLATER      = "2026-09-11T09:00:00Z"
	pMUCH_LATER = "2026-09-14T04:00:00Z"
)

func pNow() time.Time {
	t, _ := time.Parse(time.RFC3339, pNOW)
	return t
}

func sp(s string) *string { return &s }

func pw(used float64, resets string) *quota.Window {
	return &quota.Window{UsedPct: used, ResetsAt: sp(resets)}
}

func pquota(five, seven, fable *quota.Window) *quota.Quota {
	acc := "cc0"
	return &quota.Quota{FiveHour: five, SevenDay: seven, Fable: fable, UpdatedAt: pNOW, Source: "test", Account: &acc, Host: "local"}
}

func psup(model, status string, cooldown, reset *string) store.Supervisor {
	bot := "b1"
	return store.Supervisor{
		ID: "AGM", BotID: &bot, Identity: "cc0", Effort: "low", ActiveModel: model,
		Generation: 2, Status: status, CooldownUntil: cooldown, QuotaResetAt: reset, DesiredRunning: 1,
		CreatedAt: "t", UpdatedAt: "t",
	}
}

func healthy() *quota.Quota {
	return pquota(pw(24, pLATER), pw(40, pMUCH_LATER), pw(10, pMUCH_LATER))
}

func want(t *testing.T, got, exp Decision) {
	t.Helper()
	if !reflect.DeepEqual(got, exp) {
		t.Fatalf("got %+v want %+v", got, exp)
	}
}

func TestNoReadingIsNotAFullAccount(t *testing.T) {
	want(t, Decide(psup("fable", "", nil, nil), nil, "idle", pNow()), Decision{Kind: DecisionKeep})
	want(t, Decide(psup("opus", "", nil, nil), nil, "idle", pNow()), Decision{Kind: DecisionKeep})
	want(t, Decide(psup("opus", "waiting_quota", nil, sp(pEARLIER)), nil, "idle", pNow()), Decision{Kind: DecisionResume})
	want(t, Decide(psup("opus", "waiting_quota", nil, sp(pLATER)), nil, "idle", pNow()), Decision{Kind: DecisionKeep})
}

func TestACriticalSharedWindowParksTheManagerWithTheNearestReset(t *testing.T) {
	q := pquota(pw(97, pLATER), pw(96, pMUCH_LATER), pw(10, pMUCH_LATER))
	want(t, Decide(psup("fable", "", nil, nil), q, "idle", pNow()), Decision{Kind: DecisionWaitQuota, ResetAt: sp(pLATER)})
	want(t, Decide(psup("fable", "waiting_quota", nil, sp(pLATER)), q, "idle", pNow()), Decision{Kind: DecisionKeep})
	q2 := pquota(pw(97, pMUCH_LATER), nil, nil)
	want(t, Decide(psup("fable", "waiting_quota", nil, sp(pLATER)), q2, "idle", pNow()), Decision{Kind: DecisionWaitQuota, ResetAt: sp(pMUCH_LATER)})
}

func TestResetsInDifferentPrecisionsAreComparedByInstant(t *testing.T) {
	secs := "2026-09-11T09:00:00Z"
	millisLater := "2026-09-11T09:00:00.500Z"
	q := pquota(pw(97, millisLater), pw(96, secs), nil)
	want(t, Decide(psup("fable", "", nil, nil), q, "idle", pNow()), Decision{Kind: DecisionWaitQuota, ResetAt: sp(secs)})
	q = pquota(pw(97, "2026-09-11T09:00:00.000Z"), nil, nil)
	want(t, Decide(psup("fable", "waiting_quota", nil, sp(secs)), q, "idle", pNow()), Decision{Kind: DecisionKeep})
	want(t, Decide(psup("fable", "waiting_quota", nil, sp(secs)), pquota(pw(97, millisLater), nil, nil), "idle", pNow()),
		Decision{Kind: DecisionWaitQuota, ResetAt: sp(millisLater)})
}

func TestASharedLimitOutranksAnyCandidateSwitch(t *testing.T) {
	q := pquota(pw(99, pLATER), pw(40, pMUCH_LATER), pw(96, pMUCH_LATER))
	if got := Decide(psup("fable", "", nil, nil), q, "idle", pNow()); got.Kind != DecisionWaitQuota {
		t.Fatalf("got %+v", got)
	}
}

func TestTheWaitEndsWhenTheSharedWindowsAreBack(t *testing.T) {
	want(t, Decide(psup("fable", "waiting_quota", nil, sp(pLATER)), healthy(), "idle", pNow()), Decision{Kind: DecisionResume})
	stale := pquota(pw(99, pEARLIER), pw(40, pMUCH_LATER), pw(10, pMUCH_LATER))
	want(t, Decide(psup("fable", "waiting_quota", nil, sp(pEARLIER)), stale, "idle", pNow()), Decision{Kind: DecisionResume})
	both := psup("opus", "waiting_quota", sp(pLATER), sp(pLATER))
	both.FallbackTries = 1
	want(t, Decide(both, healthy(), "idle", pNow()), Decision{Kind: DecisionKeep})
	over := psup("opus", "waiting_quota", sp(pEARLIER), sp(pLATER))
	over.FallbackTries = 1
	want(t, Decide(over, healthy(), "idle", pNow()), Decision{Kind: DecisionResume})
}

func TestFableNearlyEmptyMovesToOpusOnlyWhenIdle(t *testing.T) {
	q := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), pw(96, pMUCH_LATER))
	want(t, Decide(psup("fable", "", nil, nil), q, "idle", pNow()),
		Decision{Kind: DecisionSwitchTo, Model: "opus", Reason: "fable 剩餘額度低於 5%", ResetAt: sp(pMUCH_LATER)})
	if got := Decide(psup("fable", "", nil, nil), q, "stopped", pNow()); got.Kind != DecisionSwitchTo || got.Model != "opus" {
		t.Fatalf("stopped: %+v", got)
	}
	for _, l := range []string{"busy", "starting"} {
		want(t, Decide(psup("fable", "", nil, nil), q, l, pNow()), Decision{Kind: DecisionDefer, Model: "opus"})
	}
	edge := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), pw(95, pMUCH_LATER))
	want(t, Decide(psup("fable", "", nil, nil), edge, "idle", pNow()), Decision{Kind: DecisionKeep})
}

func TestAStaleFableReadingPastItsResetDoesNotChaseTheManagerOffFable(t *testing.T) {
	stale := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), pw(98, pEARLIER))
	want(t, Decide(psup("fable", "", nil, nil), stale, "idle", pNow()), Decision{Kind: DecisionKeep})
}

func TestOpusComesHomeOnceFableIsBackAndTheCooldownIsOver(t *testing.T) {
	back := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), pw(70, pMUCH_LATER))
	want(t, Decide(psup("opus", "", sp(pEARLIER), sp(pEARLIER)), back, "idle", pNow()),
		Decision{Kind: DecisionSwitchTo, Model: "fable", Reason: "fable 剩餘額度回到 30%"})
	if got := Decide(psup("opus", "", nil, nil), back, "stopped", pNow()); got.Kind != DecisionSwitchTo || got.Model != "fable" {
		t.Fatalf("stopped: %+v", got)
	}
	want(t, Decide(psup("opus", "", sp(pLATER), nil), back, "idle", pNow()), Decision{Kind: DecisionKeep})
	want(t, Decide(psup("opus", "", sp(pEARLIER), nil), back, "busy", pNow()), Decision{Kind: DecisionDefer, Model: "fable"})
	low := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), pw(81, pMUCH_LATER))
	want(t, Decide(psup("opus", "", nil, nil), low, "idle", pNow()), Decision{Kind: DecisionKeep})
	edge := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), pw(80, pMUCH_LATER))
	if got := Decide(psup("opus", "", nil, nil), edge, "idle", pNow()); got.Kind != DecisionSwitchTo || got.Model != "fable" {
		t.Fatalf("edge: %+v", got)
	}
}

func TestAPassedFableResetCountsAsRefilledEvenIfTheReadingIsStale(t *testing.T) {
	stale := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), pw(98, pEARLIER))
	want(t, Decide(psup("opus", "", sp(pEARLIER), sp(pEARLIER)), stale, "idle", pNow()),
		Decision{Kind: DecisionSwitchTo, Model: "fable", Reason: "fable 週額度已重置"})
}

func TestWithoutAFableReadingNobodyMoves(t *testing.T) {
	q := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), nil)
	want(t, Decide(psup("fable", "", nil, nil), q, "idle", pNow()), Decision{Kind: DecisionKeep})
	want(t, Decide(psup("opus", "", nil, nil), q, "idle", pNow()), Decision{Kind: DecisionKeep})
}

func TestAPinnedSonnetIsNeverSwitchedButStillWaitsOnQuota(t *testing.T) {
	for _, fable := range []*quota.Window{pw(99, pMUCH_LATER), pw(0, pMUCH_LATER)} {
		q := pquota(pw(24, pLATER), pw(40, pMUCH_LATER), fable)
		want(t, Decide(psup("sonnet", "", nil, nil), q, "idle", pNow()), Decision{Kind: DecisionKeep})
	}
	q := pquota(pw(99, pLATER), pw(40, pMUCH_LATER), pw(10, pMUCH_LATER))
	if got := Decide(psup("sonnet", "", nil, nil), q, "idle", pNow()); got.Kind != DecisionWaitQuota {
		t.Fatalf("got %+v", got)
	}
}

func TestArgonWeeklyQuotaFieldDoesNotInterfereWithSupervisorDecisions(t *testing.T) {
	q := healthy()
	q.ArgonWeekly = &quota.Window{UsedPct: 99, ResetsAt: sp(pMUCH_LATER)}
	want(t, Decide(psup("fable", "", nil, nil), q, "idle", pNow()), Decision{Kind: DecisionKeep})
}

func TestNoBotMeansKeep(t *testing.T) {
	s := psup("fable", "", nil, nil)
	s.BotID = nil
	want(t, Decide(s, pquota(pw(99, pLATER), nil, nil), "idle", pNow()), Decision{Kind: DecisionKeep})
}

func TestCmpTSFallsBackToStringOrderForUnparseable(t *testing.T) {
	if CmpTS("2026-09-11T09:00:00Z", "2026-09-11T09:00:00.000Z") != 0 {
		t.Fatal("same instant in different precision must compare equal")
	}
	if CmpTS("bad-a", "bad-b") >= 0 {
		t.Fatal("unparseable falls back to byte order")
	}
	if !SameInstant(nil, nil) || SameInstant(sp(pLATER), nil) {
		t.Fatal("SameInstant none rules")
	}
}
