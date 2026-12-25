package schedules

import (
	"context"
	"encoding/json"
	"strings"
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
	if got := nextDueOf(t, store, "s-pick"); got != next {
		t.Fatalf("unchanged slot must keep its exact pick %s, got %s", next, got)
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

func dayDoneOf(t *testing.T, store *db.CoreStore, id string) string {
	t.Helper()
	s := getSched(t, store, id)
	if s.DayDone == nil {
		return ""
	}
	d := parseDayDone(s.DayDone)
	if d == nil {
		return *s.DayDone
	}
	out, err := json.Marshal(struct {
		Date  string   `json:"date"`
		Slots []string `json:"slots"`
	}{Date: d.Date, Slots: d.Slots})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPatchIntervalToDailySucceeds(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:00:00Z") }
	next := "2026-12-24T01:00:00.000Z"
	seedSchedSpec(t, store, "s-int", "interval", `{"mode":"interval","every_secs":3600}`, "Asia/Taipei", &next, 1)
	spec := SpecIn{Mode: "daily", Time: strPtr("09:00")}
	patchOK(t, a, "s-int", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-int"); got != "2026-12-24T01:00:00.000Z" {
		t.Fatalf("want today 09:00 +08, got %s", got)
	}
}

func TestPatchOnceToWeeklySucceeds(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:00:00Z") }
	next := "2026-12-24T12:00:00.000Z"
	seedSchedSpec(t, store, "s-once2", "once", `{"mode":"once","at":"2026-12-24T20:00"}`, "Asia/Taipei", &next, 1)
	spec := SpecIn{Mode: "weekly", Weekdays: &[]uint8{0, 1, 2, 3, 4}, Slots: &[]SlotIn{{Time: "09:00"}}}
	patchOK(t, a, "s-once2", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-once2"); got != "2026-12-24T01:00:00.000Z" {
		t.Fatalf("want today 09:00 +08, got %s", got)
	}
}

func TestPatchTwoMovesSameDayDoNotRepeat(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	next := "2026-12-24T10:00:00.000Z"
	seedSchedSpec(t, store, "s-2mv", "daily", `{"mode":"daily","slots":[{"time":"09:00"},{"time":"18:00"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-2mv")
	addOcc(t, store, s, "o-2mv", "done", "2026-12-24T01:00:00.000Z", 1)
	spec1 := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "09:30"}, {Time: "18:00"}}}
	patchOK(t, a, "s-2mv", PatchInput{Spec: &spec1})
	if got := nextDueOf(t, store, "s-2mv"); got != "2026-12-24T10:00:00.000Z" {
		t.Fatalf("after move 1 want today 18:00, got %s", got)
	}
	if got := dayDoneOf(t, store, "s-2mv"); got != `{"date":"2026-12-24","slots":["09:30"]}` {
		t.Fatalf("day_done after move 1 = %s", got)
	}
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:05:00Z") }
	spec2 := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "10:30"}, {Time: "18:00"}}}
	patchOK(t, a, "s-2mv", PatchInput{Spec: &spec2})
	if got := nextDueOf(t, store, "s-2mv"); got != "2026-12-24T10:00:00.000Z" {
		t.Fatalf("after move 2 want today 18:00 (10:30 must not rerun), got %s", got)
	}
	if got := dayDoneOf(t, store, "s-2mv"); got != `{"date":"2026-12-24","slots":["10:30"]}` {
		t.Fatalf("day_done after move 2 = %s", got)
	}
}

func TestPatchMoveWithAddedSlotNearestDone(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	next := "2026-12-25T01:00:00.000Z"
	seedSchedSpec(t, store, "s-add2", "daily", `{"mode":"daily","slots":[{"time":"09:00"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-add2")
	addOcc(t, store, s, "o-add2", "done", "2026-12-24T01:00:00.000Z", 1)
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "10:30"}, {Time: "20:00"}}}
	patchOK(t, a, "s-add2", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-add2"); got != "2026-12-24T12:00:00.000Z" {
		t.Fatalf("want today 20:00 (10:30 done as nearest), got %s", got)
	}
}

func TestPatchMoveWithRemovedSlotNearestDone(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	next := "2026-12-24T04:00:00.000Z"
	seedSchedSpec(t, store, "s-rem2", "daily", `{"mode":"daily","slots":[{"time":"09:00"},{"time":"12:00"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-rem2")
	addOcc(t, store, s, "o-rem2", "done", "2026-12-24T01:00:00.000Z", 1)
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "10:30"}}}
	patchOK(t, a, "s-rem2", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-rem2"); got != "2026-12-25T02:30:00.000Z" {
		t.Fatalf("want tomorrow 10:30, got %s", got)
	}
}

func TestPatchLabelsFollowSlot(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	next := "2026-12-24T07:00:00.000Z"
	seedSchedSpec(t, store, "s-lab", "daily", `{"mode":"daily","slots":[{"time":"09:00","label":"in"},{"time":"15:00","label":"out"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-lab")
	addOcc(t, store, s, "o-lab", "done", "2026-12-24T01:00:00.000Z", 1)
	exec(t, store, "UPDATE schedule_occurrences SET slot_label = 'in' WHERE id = 'o-lab'")
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "14:00", Label: "out"}, {Time: "18:00", Label: "in"}}}
	patchOK(t, a, "s-lab", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-lab"); got != "2026-12-24T06:00:00.000Z" {
		t.Fatalf("want today 14:00 (out runs), got %s", got)
	}
	if got := dayDoneOf(t, store, "s-lab"); got != `{"date":"2026-12-24","slots":["18:00"]}` {
		t.Fatalf("day_done = %s", got)
	}
}

func TestPatchDisableEnableBetweenMovesKeepsDone(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:28:00.000Z"
	seedSchedSpec(t, store, "s-de", "daily", `{"mode":"daily","slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-de")
	addOcc(t, store, s, "o-de", "done", "2026-12-24T00:26:00.000Z", 1)
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "17:00"}}}
	patchOK(t, a, "s-de", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-de"); got != "2026-12-25T09:00:00.000Z" {
		t.Fatalf("setup move: want tomorrow 17:00, got %s", got)
	}
	off := false
	patchOK(t, a, "s-de", PatchInput{Enabled: &off})
	if got := dayDoneOf(t, store, "s-de"); got != `{"date":"2026-12-24","slots":["17:00"]}` {
		t.Fatalf("disable must keep day_done, got %s", got)
	}
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	on := true
	patchOK(t, a, "s-de", PatchInput{Enabled: &on})
	if got := nextDueOf(t, store, "s-de"); got != "2026-12-25T09:00:00.000Z" {
		t.Fatalf("enable must not rerun today, got %s", got)
	}
}

func TestPatchNextDayRunsNormallyAfterDoneDay(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:28:00.000Z"
	seedSchedSpec(t, store, "s-nd", "daily", `{"mode":"daily","slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-nd")
	addOcc(t, store, s, "o-nd", "done", "2026-12-24T00:26:00.000Z", 1)
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "17:00"}}}
	patchOK(t, a, "s-nd", PatchInput{Spec: &spec})
	a.Now = func() time.Time { return fixedNow(t, "2026-12-25T00:00:00Z") }
	holidays := "skip"
	spec2 := SpecIn{Mode: "daily", Holidays: &holidays, Slots: &[]SlotIn{{Time: "17:00"}}}
	patchOK(t, a, "s-nd", PatchInput{Spec: &spec2})
	if got := nextDueOf(t, store, "s-nd"); got != "2026-12-26T09:00:00.000Z" {
		t.Fatalf("next day the slot must run as usual (12-25 holiday skipped by spec) got %s", got)
	}
}

func TestMaterializeSkipsDayDoneSlot(t *testing.T) {
	a, r, store, _ := newAPI(t, apiSeed)
	_ = a
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:00:00Z") }
	next := "2026-12-24T01:00:00.000Z"
	seedSchedSpec(t, store, "s-run", "daily", `{"mode":"daily","slots":[{"time":"09:00"},{"time":"10:00"}]}`, "Asia/Taipei", &next, 1)
	exec(t, store, "UPDATE schedules SET day_done = '{\"date\":\"2026-12-24\",\"slots\":[\"10:00\"]}' WHERE id = 's-run'")
	s := getSched(t, store, "s-run")
	if err := r.Materialize(context.Background(), *s, "2026-12-24T01:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if got := nextDueOf(t, store, "s-run"); got != "2026-12-25T01:00:00.000Z" {
		t.Fatalf("materialize must skip done 10:00 slot today, got %s", got)
	}
	if got := scalarStr(t, store, "SELECT CAST(COUNT(*) AS TEXT) FROM schedule_occurrences WHERE schedule_id = 's-run' AND status <> 'cancelled'"); got != "1" {
		t.Fatalf("exactly one occurrence (09:00) expected, got %s", got)
	}
}

func TestDayDoneSurvivesSoftDeleteRestoreAndCopyDefaultsNull(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	next := "2026-12-24T10:00:00.000Z"
	seedSchedSpec(t, store, "s-restore", "daily", `{"mode":"daily","slots":[{"time":"09:00"},{"time":"18:00"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-restore")
	addOcc(t, store, s, "o-restore", "done", "2026-12-24T01:00:00.000Z", 1)
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "09:30"}, {Time: "18:00"}}}
	patchOK(t, a, "s-restore", PatchInput{Spec: &spec})
	if got := dayDoneOf(t, store, "s-restore"); got != `{"date":"2026-12-24","slots":["09:30"]}` {
		t.Fatalf("setup day_done = %s", got)
	}
	exec(t, store, "UPDATE schedules SET deleted_at = '2026-12-24T02:30:00.000Z', enabled = 0, next_due = NULL WHERE id = 's-restore'")
	exec(t, store, "UPDATE schedules SET deleted_at = NULL, enabled = 1, next_due = '2026-12-24T10:00:00.000Z' WHERE id = 's-restore'")
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:10:00Z") }
	spec2 := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "10:30"}, {Time: "18:00"}}}
	patchOK(t, a, "s-restore", PatchInput{Spec: &spec2})
	if got := nextDueOf(t, store, "s-restore"); got != "2026-12-24T10:00:00.000Z" {
		t.Fatalf("after restore the done slot must stay done, got %s", got)
	}
	src := getSched(t, store, "s-restore")
	cp := *src
	cp.ID = "s-copy"
	cp.CreateCRID = nil
	cp.CreateFP = nil
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		return InsertSchedule(context.Background(), q, &cp)
	}); err != nil {
		t.Fatal(err)
	}
	if got := getSched(t, store, "s-copy"); got.DayDone != nil {
		t.Fatalf("copy by column must default day_done to NULL, got %v", *got.DayDone)
	}
}

func TestPatchKeepPickWithAddedSlotEquality(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:27:00Z") }
	next := "2026-12-24T00:28:00.000Z"
	seedSchedSpec(t, store, "s-pick2", "weekly", `{"mode":"weekly","weekdays":[0,1,2,3,4],"slots":[{"time":"08:25","until":"08:29"}]}`, "Asia/Taipei", &next, 1)
	until := "08:29"
	spec := SpecIn{Mode: "weekly", Weekdays: &[]uint8{0, 1, 2, 3, 4}, Slots: &[]SlotIn{{Time: "08:25", Until: &until}, {Time: "17:00"}}}
	patchOK(t, a, "s-pick2", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-pick2"); got != next {
		t.Fatalf("unchanged window slot must keep exact pick %s even with an added slot, got %s", next, got)
	}
}

func TestPatchDisabledStaleNextDueDoesNotSettleSlot(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:00:00Z") }
	next := "2026-12-25T07:00:00.000Z"
	seedSchedSpec(t, store, "s-stale", "daily", `{"mode":"daily","time":"15:00"}`, "Asia/Taipei", &next, 0)
	spec := SpecIn{Mode: "daily", Time: strPtr("12:00")}
	patchOK(t, a, "s-stale", PatchInput{Spec: &spec})
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	on := true
	patchOK(t, a, "s-stale", PatchInput{Enabled: &on})
	if got := nextDueOf(t, store, "s-stale"); got != "2026-12-24T04:00:00.000Z" {
		t.Fatalf("enabling must run today 12:00, got %s", got)
	}
}

func TestPatchDisabledSinceYesterdayEnableBeforeSlot(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-23T23:00:00Z") }
	next := "2026-12-23T01:00:00.000Z"
	seedSchedSpec(t, store, "s-stale2", "daily", `{"mode":"daily","time":"09:00"}`, "Asia/Taipei", &next, 0)
	spec := SpecIn{Mode: "daily", Time: strPtr("08:30")}
	patchOK(t, a, "s-stale2", PatchInput{Spec: &spec})
	a.Now = func() time.Time { return fixedNow(t, "2026-12-23T23:05:00Z") }
	on := true
	patchOK(t, a, "s-stale2", PatchInput{Enabled: &on})
	if got := nextDueOf(t, store, "s-stale2"); got != "2026-12-24T00:30:00.000Z" {
		t.Fatalf("want today 08:30 +08, got %s", got)
	}
}

func TestPatchWeeklyDisabledEnableOnLaterWeekday(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:00:00Z") }
	next := "2026-12-21T01:00:00.000Z"
	seedSchedSpec(t, store, "s-stale3", "weekly", `{"mode":"weekly","weekdays":[0],"time":"09:00"}`, "Asia/Taipei", &next, 0)
	spec := SpecIn{Mode: "weekly", Weekdays: &[]uint8{3}, Time: strPtr("10:00")}
	patchOK(t, a, "s-stale3", PatchInput{Spec: &spec})
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:05:00Z") }
	on := true
	patchOK(t, a, "s-stale3", PatchInput{Enabled: &on})
	if got := nextDueOf(t, store, "s-stale3"); got != "2026-12-24T02:00:00.000Z" {
		t.Fatalf("want today (Thu) 10:00 +08, got %s", got)
	}
}

func TestPatchTimezoneEditWhileDisabledEnableRunsToday(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:00:00Z") }
	next := "2026-12-25T07:00:00.000Z"
	seedSchedSpec(t, store, "s-stale4", "daily", `{"mode":"daily","time":"15:00"}`, "Asia/Taipei", &next, 0)
	tz := "UTC"
	spec := SpecIn{Mode: "daily", Time: strPtr("12:00")}
	patchOK(t, a, "s-stale4", PatchInput{Spec: &spec, TZ: &tz})
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T02:00:00Z") }
	on := true
	patchOK(t, a, "s-stale4", PatchInput{Enabled: &on})
	if got := nextDueOf(t, store, "s-stale4"); got != "2026-12-24T12:00:00.000Z" {
		t.Fatalf("want today 12:00 UTC, got %s", got)
	}
}

func TestPatchDisableWritesMergedSettledToDayDone(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T10:10:00Z") }
	next := "2026-12-25T00:00:00.000Z"
	seedSchedSpec(t, store, "s-mrgdis", "daily", `{"mode":"daily","slots":[{"time":"08:00"},{"time":"18:00","until":"18:29"}]}`, "Asia/Taipei", &next, 1)
	s := getSched(t, store, "s-mrgdis")
	addOcc(t, store, s, "o-mrgdis", "pending", "2026-12-24T00:00:00.000Z", 1)
	off := false
	patchOK(t, a, "s-mrgdis", PatchInput{Enabled: &off})
	if got := dayDoneOf(t, store, "s-mrgdis"); got != `{"date":"2026-12-24","slots":["18:00"]}` {
		t.Fatalf("disabling must record settled slots, got %s", got)
	}
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T10:20:00Z") }
	on := true
	patchOK(t, a, "s-mrgdis", PatchInput{Enabled: &on})
	if got := nextDueOf(t, store, "s-mrgdis"); got != "2026-12-25T00:00:00.000Z" {
		t.Fatalf("enable must not rerun merged slot today, got %s", got)
	}
}

func TestPatchDueNotYetCreatedKeptWhenSlotMovesEarlier(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:05:00Z") }
	next := "2026-12-24T01:00:00.000Z"
	seedSchedSpec(t, store, "s-due", "daily", `{"mode":"daily","time":"09:00"}`, "Asia/Taipei", &next, 1)
	spec := SpecIn{Mode: "daily", Time: strPtr("08:30")}
	patchOK(t, a, "s-due", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-due"); got != next {
		t.Fatalf("already-due run must be kept, got %s want %s", got, next)
	}
}

func TestPatchDueNotYetCreatedKeptWhenSlotMovesLater(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:05:00Z") }
	next := "2026-12-24T01:00:00.000Z"
	seedSchedSpec(t, store, "s-due2", "daily", `{"mode":"daily","time":"09:00"}`, "Asia/Taipei", &next, 1)
	spec := SpecIn{Mode: "daily", Time: strPtr("12:00")}
	patchOK(t, a, "s-due2", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-due2"); got != next {
		t.Fatalf("already-due run must be kept, got %s want %s", got, next)
	}
}

func TestPatchHolidaySettingAppliesAtOnceToDueRun(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-25T01:05:00Z") }
	next := "2026-12-25T01:00:00.000Z"
	seedSchedSpec(t, store, "s-hol", "daily", `{"mode":"daily","time":"09:00"}`, "Asia/Taipei", &next, 1)
	holidays := "skip"
	spec := SpecIn{Mode: "daily", Time: strPtr("09:00"), Holidays: &holidays}
	patchOK(t, a, "s-hol", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-hol"); got != "2026-12-26T01:00:00.000Z" {
		t.Fatalf("holiday skip set today must skip the still-due run, got %s", got)
	}
}

func TestPatchOnlyHolidaySetOnWorkdaySkipsToday(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:00:00Z") }
	next := "2026-12-24T01:00:00.000Z"
	seedSchedSpec(t, store, "s-hol2", "daily", `{"mode":"daily","time":"09:00"}`, "Asia/Taipei", &next, 1)
	holidays := "only"
	spec := SpecIn{Mode: "daily", Time: strPtr("09:00"), Holidays: &holidays}
	patchOK(t, a, "s-hol2", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-hol2"); got != "2026-12-25T01:00:00.000Z" {
		t.Fatalf("only-holiday set on a workday must skip today (next holiday is 12-25), got %s", got)
	}
}

func TestPatchKeptDueSettlesMovedSlotThenMaterializeOnce(t *testing.T) {
	a, r, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:00:10Z") }
	next := "2026-12-24T01:00:00.000Z"
	seedSchedSpec(t, store, "s-due3", "daily", `{"mode":"daily","slots":[{"time":"09:00"},{"time":"15:00"}]}`, "Asia/Taipei", &next, 1)
	spec := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "09:30"}, {Time: "15:00"}}}
	patchOK(t, a, "s-due3", PatchInput{Spec: &spec})
	if got := nextDueOf(t, store, "s-due3"); got != next {
		t.Fatalf("kept due must remain next_due, got %s want %s", got, next)
	}
	if got := dayDoneOf(t, store, "s-due3"); got != `{"date":"2026-12-24","slots":["09:30"]}` {
		t.Fatalf("kept due must settle mapped slot, day_done=%s", got)
	}
	s := getSched(t, store, "s-due3")
	if err := r.Materialize(context.Background(), *s, "2026-12-24T01:00:20.000Z"); err != nil {
		t.Fatal(err)
	}
	if got := nextDueOf(t, store, "s-due3"); got != "2026-12-24T07:00:00.000Z" {
		t.Fatalf("after kept run next must be today 15:00 (09:30 settled), got %s", got)
	}
	if got := scalarStr(t, store, "SELECT CAST(COUNT(*) AS TEXT) FROM schedule_occurrences WHERE schedule_id = 's-due3' AND status <> 'cancelled'"); got != "1" {
		t.Fatalf("kept due must materialize exactly once, got %s occurrences", got)
	}
}

func TestPatchOverdueDueSurvivesSecondEditBeforeTick(t *testing.T) {
	a, r, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:00:05Z") }
	next := "2026-12-24T01:00:00.000Z"
	seedSchedSpec(t, store, "s-due4", "daily", `{"mode":"daily","slots":[{"time":"09:00"},{"time":"15:00"}]}`, "Asia/Taipei", &next, 1)
	spec1 := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "09:30"}, {Time: "15:00"}}}
	patchOK(t, a, "s-due4", PatchInput{Spec: &spec1})
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T01:00:12Z") }
	spec2 := SpecIn{Mode: "daily", Slots: &[]SlotIn{{Time: "09:30"}, {Time: "16:00"}}}
	patchOK(t, a, "s-due4", PatchInput{Spec: &spec2})
	if got := nextDueOf(t, store, "s-due4"); got != next {
		t.Fatalf("second edit before tick must keep owed due, got %s want %s", got, next)
	}
	if got := dayDoneOf(t, store, "s-due4"); got != `{"date":"2026-12-24","slots":["09:30"]}` {
		t.Fatalf("09:30 must stay settled, got %s", got)
	}
	s := getSched(t, store, "s-due4")
	if err := r.Materialize(context.Background(), *s, "2026-12-24T01:00:20.000Z"); err != nil {
		t.Fatal(err)
	}
	if got := nextDueOf(t, store, "s-due4"); got != "2026-12-24T08:00:00.000Z" {
		t.Fatalf("after owed run next must be today 16:00, got %s", got)
	}
	if got := scalarStr(t, store, "SELECT CAST(COUNT(*) AS TEXT) FROM schedule_occurrences WHERE schedule_id = 's-due4' AND status <> 'cancelled'"); got != "1" {
		t.Fatalf("owed due must materialize exactly once, got %s occurrences", got)
	}
}

func TestPatchDisabledSpecOnlyEditInvalidStoredTZIs400(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:00:00Z") }
	next := "2026-12-23T01:00:00.000Z"
	seedSchedSpec(t, store, "s-oldbad2", "daily", `{"mode":"daily","time":"09:00"}`, "Mars/Olympus", &next, 0)
	spec := SpecIn{Mode: "daily", Time: strPtr("10:00")}
	_, e := a.Patch(context.Background(), "s-oldbad2", PatchInput{Spec: &spec})
	if e == nil || e.Status != 400 {
		t.Fatalf("want 400 naming the tz, got %+v", e)
	}
	if msg, _ := e.Body["message"].(string); !strings.Contains(msg, "Mars/Olympus") {
		t.Fatalf("400 must name the timezone, got %v", e.Body)
	}
	if got := getSched(t, store, "s-oldbad2"); got.TZ != "Mars/Olympus" || got.SpecJSON != `{"mode":"daily","time":"09:00"}` {
		t.Fatalf("refused patch must write nothing, got tz=%s spec=%s", got.TZ, got.SpecJSON)
	}
}

func TestPatchInvalidNewTZIs400EnabledOrDisabled(t *testing.T) {
	for _, enabled := range []int64{1, 0} {
		a, _, store, _ := newAPI(t, apiSeed)
		a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:00:00Z") }
		next := "2026-12-24T01:00:00.000Z"
		id := "s-badtz"
		if enabled == 0 {
			id = "s-badtz-off"
		}
		seedSchedSpec(t, store, id, "daily", `{"mode":"daily","time":"09:00"}`, "Asia/Taipei", &next, enabled)
		bad := "Mars/Olympus"
		_, e := a.Patch(context.Background(), id, PatchInput{TZ: &bad})
		if e == nil || e.Status != 400 {
			t.Fatalf("enabled=%d: want 400, got %+v", enabled, e)
		}
		if got := getSched(t, store, id).TZ; got != "Asia/Taipei" {
			t.Fatalf("enabled=%d: tz must be unchanged after refusal, got %s", enabled, got)
		}
	}
}

func TestPatchInvalidStoredTZStaysEditableAndRepairable(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	a.Now = func() time.Time { return fixedNow(t, "2026-12-24T00:00:00Z") }
	next := "2026-12-23T01:00:00.000Z"
	seedSchedSpec(t, store, "s-oldbad", "daily", `{"mode":"daily","time":"09:00"}`, "Mars/Olympus", &next, 0)
	name := "改名"
	patchOK(t, a, "s-oldbad", PatchInput{Name: &name})
	spec := SpecIn{Mode: "daily", Time: strPtr("10:00")}
	tz := "Asia/Taipei"
	patchOK(t, a, "s-oldbad", PatchInput{Spec: &spec, TZ: &tz})
	on := true
	patchOK(t, a, "s-oldbad", PatchInput{Enabled: &on})
	if got := nextDueOf(t, store, "s-oldbad"); got != "2026-12-24T02:00:00.000Z" {
		t.Fatalf("want today 10:00 +08 after repair, got %s", got)
	}
}
