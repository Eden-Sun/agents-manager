package quota

import (
	"strings"
	"testing"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func tm(t *testing.T, s string) time.Time {
	t.Helper()
	at, ok := parseRFC3339(s)
	if !ok {
		t.Fatalf("bad time %q", s)
	}
	return at
}

func mk(t *testing.T, s string) Mark {
	t.Helper()
	m, ok := ParseMark(s)
	if !ok {
		t.Fatalf("bad mark %q", s)
	}
	return m
}

func krow(t *testing.T, state string, attempts int64, updated string) *KickRow {
	return &KickRow{State: state, Attempts: attempts, UpdatedAt: tm(t, updated)}
}

const kickReset = "2026-12-05T10:00:00.000Z"

func mkPtr(m Mark) *Mark { return &m }

func TestNothingHappensBeforeTheResetPlusGrace(t *testing.T) {
	t.Parallel()
	r := mk(t, kickReset)
	got := StepKickstart(true, &r, nil, tm(t, "2026-12-05T09:59:59.000Z"), nil)
	if got.Kind != StepArm || got.Mark != r {
		t.Fatalf("got %+v, want arm", got)
	}
	if got := StepKickstart(true, &r, &r, tm(t, "2026-12-05T10:00:14.999Z"), nil); got.Kind != StepIdle {
		t.Fatalf("got %+v, want idle", got)
	}
}

func TestTheAttemptFiresAtResetPlusFifteenSeconds(t *testing.T) {
	t.Parallel()
	r := mk(t, kickReset)
	got := StepKickstart(true, &r, &r, tm(t, "2026-12-05T10:00:15.000Z"), nil)
	if got.Kind != StepAttempt || got.Mark != r || got.Attempt != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestAFutureReadingIsArmedNotAttempted(t *testing.T) {
	t.Parallel()
	r := mk(t, "2026-12-05T11:00:00.000Z")
	if got := StepKickstart(true, &r, nil, tm(t, "2026-12-05T10:00:00.000Z"), nil); got.Kind != StepArm || got.Mark != r {
		t.Fatalf("got %+v", got)
	}
}

func TestAPollerThatAlreadySawTheNewWindowStillFiresForTheArmedOldOne(t *testing.T) {
	t.Parallel()
	old := mk(t, kickReset)
	fresh := mk(t, "2026-12-12T10:00:00.000Z")
	got := StepKickstart(true, &fresh, &old, tm(t, "2026-12-05T10:00:20.000Z"), nil)
	if got.Kind != StepAttempt || got.Mark != old || got.Attempt != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestADoneResetPointNeverFiresAgainAndArmsTheNextWindow(t *testing.T) {
	t.Parallel()
	old := mk(t, kickReset)
	done := krow(t, "done", 1, "2026-12-05T10:00:20.000Z")
	now := tm(t, "2026-12-05T11:00:00.000Z")
	if got := StepKickstart(true, &old, &old, now, done); got.Kind != StepIdle {
		t.Fatalf("got %+v, want idle", got)
	}
	fresh := mk(t, "2026-12-12T10:00:00.000Z")
	if got := StepKickstart(true, &fresh, &old, now, done); got.Kind != StepArm || got.Mark != fresh {
		t.Fatalf("got %+v, want arm fresh", got)
	}
}

func TestARestartReadsTheDoneRowAndDoesNotFireAgain(t *testing.T) {
	t.Parallel()
	r := mk(t, kickReset)
	done := krow(t, "done", 1, "2026-12-05T10:00:20.000Z")
	if got := StepKickstart(true, &r, nil, tm(t, "2026-12-06T00:00:00.000Z"), done); got.Kind != StepIdle {
		t.Fatalf("got %+v", got)
	}
}

func TestAFailedRowIsTerminalToo(t *testing.T) {
	t.Parallel()
	r := mk(t, kickReset)
	failed := krow(t, "failed", 1, "2026-12-05T10:00:20.000Z")
	if got := StepKickstart(true, &r, &r, tm(t, "2026-12-07T00:00:00.000Z"), failed); got.Kind != StepIdle {
		t.Fatalf("got %+v", got)
	}
}

func TestAPendingRowRetriesOnlyAfterTenMinutesAndAtMostThreeTimes(t *testing.T) {
	t.Parallel()
	r := mk(t, kickReset)
	pending := krow(t, "pending", 1, "2026-12-05T10:00:20.000Z")
	if got := StepKickstart(true, &r, &r, tm(t, "2026-12-05T10:09:59.000Z"), pending); got.Kind != StepIdle {
		t.Fatalf("9:59 got %+v", got)
	}
	if got := StepKickstart(true, &r, &r, tm(t, "2026-12-05T10:10:20.000Z"), pending); got.Kind != StepAttempt || got.Attempt != 2 {
		t.Fatalf("10:10 got %+v", got)
	}
	third := krow(t, "pending", 3, "2026-12-05T10:20:20.000Z")
	if got := StepKickstart(true, &r, &r, tm(t, "2026-12-05T11:00:00.000Z"), third); got.Kind != StepIdle {
		t.Fatalf("third got %+v", got)
	}
}

func TestADisabledIdentityNeverFires(t *testing.T) {
	t.Parallel()
	r := mk(t, kickReset)
	if got := StepKickstart(false, &r, &r, tm(t, "2026-12-06T00:00:00.000Z"), nil); got.Kind != StepIdle {
		t.Fatalf("got %+v", got)
	}
}

func TestAReProbeThatLeavesTheResetUnchangedIsNotAReset(t *testing.T) {
	t.Parallel()
	old := mk(t, kickReset)
	fresh := mk(t, "2026-12-12T10:00:00.000Z")
	if ConfirmedReset(old, mkPtr(old)) {
		t.Fatal("same reset is not confirmed")
	}
	if ConfirmedReset(old, nil) {
		t.Fatal("no reading is not confirmed")
	}
	if !ConfirmedReset(old, mkPtr(fresh)) {
		t.Fatal("later reset must be confirmed")
	}
}

func TestHeldPromptsReleaseInsteadOfSendingARequest(t *testing.T) {
	t.Parallel()
	if AfterConfirm(2) != "released" || AfterConfirm(0) != "kick" {
		t.Fatal("held prompts must release, none must kick")
	}
}

func TestLightestFlashPrefersLowAndIsNoneWithoutACache(t *testing.T) {
	t.Parallel()
	snap := map[string]any{"models": []any{
		map[string]any{"id": "gemini-3.8-flash-medium"},
		map[string]any{"id": "gemini-3.8-flash-low"},
		map[string]any{"id": "gemini-4-argon-low"},
	}}
	if id, ok := LightestFlash(snap); !ok || id != "gemini-3.8-flash-low" {
		t.Fatalf("got %q %v", id, ok)
	}
	if _, ok := LightestFlash(map[string]any{"models": []any{map[string]any{"id": "gemini-4-argon-low"}}}); ok {
		t.Fatal("no flash model must be none")
	}
	if _, ok := LightestFlash(map[string]any{}); ok {
		t.Fatal("empty snapshot must be none")
	}
}

func TestATaipeiResetIsShownInPlusEight(t *testing.T) {
	t.Parallel()
	if got := KickTaipei(tm(t, kickReset)); got != "12/05 18:00 (+8)" {
		t.Fatalf("got %q", got)
	}
}

func TestAnAuthFailureIsTerminalOnTheFirstAttempt(t *testing.T) {
	t.Parallel()
	auth, text := Miss{Kind: MissAuth}.Describe()
	if !auth || !strings.Contains(text, "重新登入") {
		t.Fatalf("auth=%v text=%q", auth, text)
	}
	if auth, _ := (Miss{Kind: MissFailed, Message: "timeout"}).Describe(); auth {
		t.Fatal("a plain failure must not be auth")
	}
}

func TestMarkOfReadsOnlyAUsableSevenDayReset(t *testing.T) {
	t.Parallel()
	if _, ok := MarkOf(nil); ok {
		t.Fatal("no window is no mark")
	}
	if _, ok := MarkOf(&qm.Window{}); ok {
		t.Fatal("a window without a reset is no mark")
	}
	bad := "not-a-time"
	if _, ok := MarkOf(&qm.Window{ResetsAt: &bad}); ok {
		t.Fatal("an unparseable reset is no mark")
	}
	good := kickReset
	m, ok := MarkOf(&qm.Window{ResetsAt: &good})
	if !ok || m.Raw != kickReset {
		t.Fatalf("got %+v %v", m, ok)
	}
}

func TestFirstMarkUsesOnlyTheFirstRow(t *testing.T) {
	t.Parallel()
	if _, ok := FirstMark(nil); ok {
		t.Fatal("no rows is no mark")
	}
	good := "2026-12-12T10:00:00.000Z"
	later := kickReset
	rows := []KeyedQuota{
		{Key: "a", Quota: qm.Quota{}},
		{Key: "b", Quota: qm.Quota{SevenDay: &qm.Window{ResetsAt: &good}}},
	}
	if _, ok := FirstMark(rows); ok {
		t.Fatal("the first row without a reset decides; the second row must not be used")
	}
	rows[0].Quota.SevenDay = &qm.Window{ResetsAt: &later}
	m, ok := FirstMark(rows)
	if !ok || m.Raw != kickReset {
		t.Fatalf("got %+v %v", m, ok)
	}
}
