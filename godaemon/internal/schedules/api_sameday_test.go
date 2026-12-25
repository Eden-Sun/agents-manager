package schedules

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func fixedNow(t *testing.T, at string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func seedSchedSpec(t *testing.T, store *db.CoreStore, id, mode, specJSON, tz string, nextDue *string, enabled int64) {
	t.Helper()
	seedSchedule(t, store, id)
	exec(t, store, "UPDATE schedules SET mode = ?, spec_json = ?, tz = ?, next_due = ?, enabled = ? WHERE id = ?", mode, specJSON, tz, nextDue, enabled, id)
}

func addOcc(t *testing.T, store *db.CoreStore, s *Schedule, id, status, scheduledFor string, generation int64) {
	t.Helper()
	o := &Occurrence{ID: id, ScheduleID: s.ID, Source: "scheduled", ScheduledFor: scheduledFor, Generation: generation, BotID: s.BotID,
		Prompt: s.Prompt, Status: status, AttemptNo: 1, CreatedAt: scheduledFor, UpdatedAt: scheduledFor}
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		return InsertOccurrence(context.Background(), q, o)
	}); err != nil {
		t.Fatal(err)
	}
}

func nextDueOf(t *testing.T, store *db.CoreStore, id string) string {
	t.Helper()
	s := getSched(t, store, id)
	if s.NextDue == nil {
		return ""
	}
	return *s.NextDue
}

func patchOK(t *testing.T, a *API, id string, in PatchInput) {
	t.Helper()
	if _, e := a.Patch(context.Background(), id, in); e != nil {
		t.Fatalf("patch: %v %v", e.Status, e.Body)
	}
}

func TestPatchSameDayRanWindowSkipsToNextWorkday(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-25T00:28:00.000Z"
	seedSchedSpec(t, store, "s-s1", "weekly", `{"mode":"weekly","weekdays":[0,1,2,3,4],"slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-s1")
	addOcc(t, store, s, "o-ran", "done", "2026-12-24T00:26:00.000Z", 1)
	holidays := "skip"
	until := "08:29"
	spec := SpecIn{Mode: "weekly", Weekdays: &[]uint8{0, 1, 2, 3, 4}, Holidays: &holidays, Slots: &[]SlotIn{{Time: "08:25", Until: &until}}}
	patchOK(t, a, "s-s1", PatchInput{Spec: &spec})
	got := nextDueOf(t, store, "s-s1")
	parsed, perr := time.Parse(time.RFC3339, got)
	if perr != nil {
		t.Fatalf("next_due %q does not parse: %v", got, perr)
	}
	loc, lerr := time.LoadLocation("Asia/Taipei")
	if lerr != nil {
		t.Fatal(lerr)
	}
	local := parsed.In(loc)
	if local.Format("2006-01-02") != "2026-12-28" || local.Hour() != 8 || local.Minute() < 25 || local.Minute() > 29 {
		t.Fatalf("want next workday 2026-12-28 inside the 08:25-08:29 window, got %s", got)
	}
}

func TestPatchSameDayKeepsUnmaterialisedPick(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:28:00.000Z"
	seedSchedSpec(t, store, "s-pick", "weekly", `{"mode":"weekly","weekdays":[0,1,2,3,4],"slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 1)
	holidays := "skip"
	until := "08:29"
	spec := SpecIn{Mode: "weekly", Weekdays: &[]uint8{0, 1, 2, 3, 4}, Holidays: &holidays, Slots: &[]SlotIn{{Time: "08:25", Until: &until}}}
	patchOK(t, a, "s-pick", PatchInput{Spec: &spec})
	got := nextDueOf(t, store, "s-pick")
	parsed, perr := time.Parse(time.RFC3339, got)
	if perr != nil {
		t.Fatalf("next_due %q does not parse: %v", got, perr)
	}
	loc, lerr := time.LoadLocation("Asia/Taipei")
	if lerr != nil {
		t.Fatal(lerr)
	}
	local := parsed.In(loc)
	if local.Format("2006-01-02 15:04:05") < "2026-12-24 08:27:00" || local.Format("2006-01-02 15:04:05") > "2026-12-24 08:28:00" {
		t.Fatalf("want today inside the window and no later than the kept pick %s, got %s", next, got)
	}
}

func TestPatchPendingSurvivesEditWithOriginalPrompt(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:25:00.000Z"
	seedSchedSpec(t, store, "s-pend", "daily", `{"mode":"daily","time":"08:25"}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-pend")
	addOcc(t, store, s, "o-pend", "pending", "2026-12-24T00:25:00.000Z", 1)
	name := "新名字"
	prompt := "新的提示"
	tm := "09:00"
	spec := SpecIn{Mode: "daily", Time: &tm}
	patchOK(t, a, "s-pend", PatchInput{Name: &name, Prompt: &prompt, Spec: &spec})
	if got := occStatus(t, store, "o-pend"); got != "pending" {
		t.Fatalf("open run must survive the edit, status=%s", got)
	}
	if got := scalarStr(t, store, "SELECT CAST(generation AS TEXT) FROM schedule_occurrences WHERE id = 'o-pend'"); got != "2" {
		t.Fatalf("occurrence generation must sync to the schedule, got %s", got)
	}
	if got := getSched(t, store, "s-pend").Generation; got != 2 {
		t.Fatalf("schedule generation = %d, want 2", got)
	}
	if got := scalarStr(t, store, "SELECT prompt FROM schedule_occurrences WHERE id = 'o-pend'"); got != s.Prompt {
		t.Fatalf("open run must keep its original prompt, got %q", got)
	}
	if got := scalarStr(t, store, "SELECT scheduled_for FROM schedule_occurrences WHERE id = 'o-pend'"); got != "2026-12-24T00:25:00.000Z" {
		t.Fatalf("open run must keep its scheduled time, got %s", got)
	}
	if got := scalarStr(t, store, "SELECT CAST(COUNT(*) AS TEXT) FROM schedule_occurrences WHERE schedule_id = 's-pend' AND status = 'cancelled'"); got != "0" {
		t.Fatalf("no cancelled row may be created, got %s", got)
	}
}

func TestPatchQueuedAndRetryWaitSurviveEdit(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:25:00.000Z"
	seedSchedSpec(t, store, "s-q", "daily", `{"mode":"daily","time":"08:25"}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-q")
	addOcc(t, store, s, "o-q", "queued", "2026-12-24T00:25:00.000Z", 1)
	insertTurn(t, store, "t-q", "queued", "pending", nil)
	exec(t, store, "UPDATE schedule_occurrences SET status = 'queued', turn_id = 't-q', conversation_id = 'c1' WHERE id = 'o-q'")
	name := "改名"
	patchOK(t, a, "s-q", PatchInput{Name: &name})
	if got := occStatus(t, store, "o-q"); got != "queued" {
		t.Fatalf("queued run must survive, status=%s", got)
	}
	if got := scalarStr(t, store, "SELECT CAST(generation AS TEXT) FROM schedule_occurrences WHERE id = 'o-q'"); got != "2" {
		t.Fatalf("queued generation must sync, got %s", got)
	}
	seedSchedSpec(t, store, "s-r", "daily", `{"mode":"daily","time":"08:25"}`, "Asia/Taipei", &next, 1)
	s2 := getSched(t, store, "s-r")
	addOcc(t, store, s2, "o-r", "pending", "2026-12-24T00:25:00.000Z", 1)
	exec(t, store, "UPDATE schedule_occurrences SET next_retry_at = '2026-12-24T00:30:00.000Z' WHERE id = 'o-r'")
	patchOK(t, a, "s-r", PatchInput{Name: &name})
	if got := occStatus(t, store, "o-r"); got != "pending" {
		t.Fatalf("retry-wait run must survive, status=%s", got)
	}
	if got := scalarStr(t, store, "SELECT CAST(generation AS TEXT) FROM schedule_occurrences WHERE id = 'o-r'"); got != "2" {
		t.Fatalf("retry-wait generation must sync, got %s", got)
	}
}

func TestPatchNameOnlyDoesNotMovePastNextDue(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-23T00:25:00.000Z"
	seedSchedSpec(t, store, "s-name", "daily", `{"mode":"daily","time":"08:25"}`, "Asia/Taipei", &next, 1)
	name := "改名"
	patchOK(t, a, "s-name", PatchInput{Name: &name})
	if got := nextDueOf(t, store, "s-name"); got != next {
		t.Fatalf("name edit must not move next_due, got %s", got)
	}
}

func TestPatchDisableStillCancelsOpenRun(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:25:00.000Z"
	seedSchedSpec(t, store, "s-dis", "daily", `{"mode":"daily","time":"08:25"}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-dis")
	addOcc(t, store, s, "o-dis", "pending", "2026-12-24T00:25:00.000Z", 1)
	off := false
	patchOK(t, a, "s-dis", PatchInput{Enabled: &off})
	if got := occStatus(t, store, "o-dis"); got != "cancelled" {
		t.Fatalf("disable must still cancel the open run, status=%s", got)
	}
}

func TestPatchEnableAfterTodaysRunDoesNotRepeat(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:28:00.000Z"
	seedSchedSpec(t, store, "s-en", "weekly", `{"mode":"weekly","weekdays":[0,1,2,3,4],"slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 0)
	s := getSched(t, store, "s-en")
	addOcc(t, store, s, "o-en", "done", "2026-12-24T00:26:00.000Z", 1)
	on := true
	patchOK(t, a, "s-en", PatchInput{Enabled: &on})
	got := nextDueOf(t, store, "s-en")
	if len(got) < 10 || got[:10] != "2026-12-25" {
		t.Fatalf("enabling after today's run must schedule the next day, got %s", got)
	}
}

func TestPatchTwoSlotsRanOneKeepsTodaySecond(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:00:00Z") }
	next := "2026-12-24T10:00:00.000Z"
	seedSchedSpec(t, store, "s-two", "daily", `{"mode":"daily","slots":[{"time":"08:00"},{"time":"18:00"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-two")
	addOcc(t, store, s, "o-two", "done", "2026-12-24T00:00:00.000Z", 1)
	holidays := "skip"
	spec := SpecIn{Mode: "daily", Holidays: &holidays, Slots: &[]SlotIn{{Time: "08:00"}, {Time: "18:00"}}}
	patchOK(t, a, "s-two", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-two"); got != next {
		t.Fatalf("want today 18:00 +08 kept, got %s", got)
	}
}

func TestPatchMovedSlotDoesNotRunAgainToday(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-25T09:00:00.000Z"
	seedSchedSpec(t, store, "s-mv", "daily", `{"mode":"daily","slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-mv")
	addOcc(t, store, s, "o-mv", "done", "2026-12-24T00:26:00.000Z", 1)
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "17:00"}}}
	patchOK(t, a, "s-mv", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-mv"); got != "2026-12-25T09:00:00.000Z" {
		t.Fatalf("moved slot must wait until tomorrow, got %s", got)
	}
}

func TestPatchAddedSlotStillRunsToday(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-25T00:25:00.000Z"
	seedSchedSpec(t, store, "s-add", "daily", `{"mode":"daily","slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-add")
	addOcc(t, store, s, "o-add", "done", "2026-12-24T00:26:00.000Z", 1)
	until := "08:29"
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "08:25", Until: &until}, {Time: "17:00"}}}
	patchOK(t, a, "s-add", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-add"); got != "2026-12-24T09:00:00.000Z" {
		t.Fatalf("added slot must run today, got %s", got)
	}
}

func TestPatchTimezoneChangeUsesNewLocalDate(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:00:00Z") }
	next := "2026-12-25T00:30:00.000Z"
	seedSchedSpec(t, store, "s-tz", "daily", `{"mode":"daily","time":"08:30"}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-tz")
	addOcc(t, store, s, "o-tz", "done", "2026-12-24T00:30:00.000Z", 1)
	tz := "UTC"
	patchOK(t, a, "s-tz", PatchInput{TZ: &tz})
	if got := nextDueOf(t, store, "s-tz"); got != "2026-12-25T08:30:00.000Z" {
		t.Fatalf("want tomorrow 08:30 UTC, got %s", got)
	}
}

func TestPatchDSTZoneUsesLocalDate(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-10-31T15:00:00Z") }
	next := "2026-11-01T13:00:00.000Z"
	seedSchedSpec(t, store, "s-dst", "daily", `{"mode":"daily","time":"09:00"}`, "America/New_York", &next, 1)
	s := getSched(t, store, "s-dst")
	addOcc(t, store, s, "o-dst", "done", "2026-10-31T13:00:00.000Z", 1)
	holidays := "skip"
	spec := SpecIn{Mode: "daily", Time: strPtr("09:00"), Holidays: &holidays}
	patchOK(t, a, "s-dst", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-dst"); got != "2026-11-01T14:00:00.000Z" {
		t.Fatalf("want 2026-11-01 09:00 EST (14:00Z), got %s", got)
	}
}

func TestPatchFinishedOnceRenameKeepsNilNextDue(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	seedSchedSpec(t, store, "s-once", "once", `{"mode":"once","at":"2026-12-20T00:25:00Z"}`, "Asia/Taipei", nil, 1)
	name := "改名"
	patchOK(t, a, "s-once", PatchInput{Name: &name})
	if got := nextDueOf(t, store, "s-once"); got != "" {
		t.Fatalf("finished once must keep nil next_due, got %s", got)
	}
	if got := getSched(t, store, "s-once").Name; got != name {
		t.Fatalf("rename must still apply, got %q", got)
	}
}

func TestPatchSecondEditAfterMoveDoesNotRepeat(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:28:00.000Z"
	seedSchedSpec(t, store, "s-mv2", "daily", `{"mode":"daily","slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-mv2")
	addOcc(t, store, s, "o-mv2", "done", "2026-12-24T00:26:00.000Z", 1)
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "17:00"}}}
	patchOK(t, a, "s-mv2", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-mv2"); got != "2026-12-25T09:00:00.000Z" {
		t.Fatalf("setup move: want tomorrow 17:00 +08, got %s", got)
	}
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	holidays := "skip"
	spec2 := SpecIn{Mode: "daily", Holidays: &holidays, Slots: &[]SlotIn{{Time: "17:00"}}}
	patchOK(t, a, "s-mv2", PatchInput{Spec: &spec2})
	if got := nextDueOf(t, store, "s-mv2"); got != "2026-12-26T09:00:00.000Z" {
		t.Fatalf("second edit must not rerun today (12-25 is a holiday), got %s", got)
	}
}

func TestPatchMergedSecondSlotDoesNotRepeatAfterEditInWindow(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T10:10:00Z") }
	next := "2026-12-25T00:00:00.000Z"
	seedSchedSpec(t, store, "s-mg", "daily", `{"mode":"daily","slots":[{"time":"08:00"},{"time":"18:00","until":"18:29"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-mg")
	addOcc(t, store, s, "o-mg", "pending", "2026-12-24T00:00:00.000Z", 1)
	holidays := "skip"
	until := "18:29"
	spec := SpecIn{Mode: "daily", Holidays: &holidays, Slots: &[]SlotIn{{Time: "08:00"}, {Time: "18:00", Until: &until}}}
	patchOK(t, a, "s-mg", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-mg"); got != "2026-12-26T00:00:00.000Z" {
		t.Fatalf("merged slot must not run again today (12-25 is a holiday), got %s", got)
	}
	if got := occStatus(t, store, "o-mg"); got != "pending" {
		t.Fatalf("open run must survive, status=%s", got)
	}
}

func TestPatchEnableAfterDaysDisabledRunsTodaysSlot(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-23T23:00:00Z") }
	next := "2026-12-21T00:26:00.000Z"
	seedSchedSpec(t, store, "s-days", "daily", `{"mode":"daily","slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 0)
	on := true
	patchOK(t, a, "s-days", PatchInput{Enabled: &on})
	got := nextDueOf(t, store, "s-days")
	parsed, perr := time.Parse(time.RFC3339, got)
	if perr != nil {
		t.Fatalf("next_due %q does not parse: %v", got, perr)
	}
	loc, lerr := time.LoadLocation("Asia/Taipei")
	if lerr != nil {
		t.Fatal(lerr)
	}
	local := parsed.In(loc)
	if local.Format("2006-01-02") != "2026-12-24" || local.Hour() != 8 || local.Minute() < 25 || local.Minute() > 29 {
		t.Fatalf("enabling before today's slot must run today, got %s", got)
	}
}
