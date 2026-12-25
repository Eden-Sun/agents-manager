package schedcore

import (
	"testing"
	"time"
)

func pickLo(lo, hi int64) int64 { return lo }
func pickHi(lo, hi int64) int64 { return hi }

func windowSpec(holidays string) Spec {
	until := "08:29"
	return Spec{Mode: "weekly", Weekdays: []uint8{0, 1, 2, 3, 4}, Holidays: holidays, Slots: []Slot{{Time: "08:25", Until: &until}}}
}

func TestNextAfterEditRanSlotSkipsToNextWorkday(t *testing.T) {
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 26)}}
	pick := taipei(2026, 12, 24, 8, 28)
	got, ok, _, err := NextAfterEdit(windowSpec(""), windowSpec("skip"), "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), &pick, true, nil, ran, pickLo)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got.In(taipeiLoc(t)).Format("2006-01-02") != "2026-12-28" {
		t.Fatalf("want next workday 2026-12-28, got %v", got)
	}
}

func TestNextAfterEditKeepsValidPick(t *testing.T) {
	pick := taipei(2026, 12, 24, 8, 28)
	got, ok, _, err := NextAfterEdit(windowSpec(""), windowSpec("skip"), "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), &pick, true, nil, nil, pickHi)
	if err != nil || !ok || !got.Equal(pick) {
		t.Fatalf("want kept pick %v, got %v ok=%v err=%v", pick, got, ok, err)
	}
}

func TestNextAfterEditDisabledIgnoresOldPick(t *testing.T) {
	pick := taipei(2026, 12, 24, 8, 28)
	got, ok, _, err := NextAfterEdit(windowSpec(""), windowSpec("skip"), "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), &pick, false, nil, nil, pickHi)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 8, 29)) {
		t.Fatalf("want computed window end, got %v ok=%v err=%v", got, ok, err)
	}
}

func taipeiLoc(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestNextAfterEditTwoSlotsRanOneStillRunsOther(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:00"}, {Time: "18:00"}}}
	now := taipei(2026, 12, 24, 9, 0)
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 0)}}
	got, ok, _, err := NextAfterEdit(old, old, "Asia/Taipei", "Asia/Taipei", now, nil, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 18, 0)) {
		t.Fatalf("want today 18:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditMovedSlotDoesNotRunToday(t *testing.T) {
	until := "08:29"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}}}
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "17:00"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 26)}}
	got, ok, done, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), nil, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 17, 0)) {
		t.Fatalf("want tomorrow 17:00, got %v ok=%v err=%v", got, ok, err)
	}
	if done == nil || done.Date != "2026-12-24" || len(done.Slots) != 1 || done.Slots[0] != "17:00" {
		t.Fatalf("want day_done {2026-12-24 [17:00]}, got %+v", done)
	}
}

func TestNextAfterEditAddedSlotRunsToday(t *testing.T) {
	until := "08:29"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}}}
	added := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}, {Time: "17:00"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 26)}}
	got, ok, _, err := NextAfterEdit(old, added, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), nil, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 17, 0)) {
		t.Fatalf("want today 17:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditLabelFallbackMapsRanSlot(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:00", Label: "A"}, {Time: "18:00", Label: "B"}}}
	now := taipei(2026, 12, 24, 9, 0)
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 18, 0), Label: "B"}}
	got, ok, _, err := NextAfterEdit(old, old, "Asia/Taipei", "Asia/Taipei", now, nil, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 8, 0)) {
		t.Fatalf("want tomorrow 08:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditTimezoneChangeUsesNewLocalDate(t *testing.T) {
	old := Spec{Mode: "daily", Time: "08:30"}
	now := utc(2026, 12, 24, 1, 0)
	ran := []RanOccurrence{{When: utc(2026, 12, 24, 0, 30)}}
	got, ok, done, err := NextAfterEdit(old, old, "Asia/Taipei", "UTC", now, nil, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(utc(2026, 12, 25, 8, 30)) {
		t.Fatalf("want tomorrow 08:30 UTC, got %v ok=%v err=%v", got, ok, err)
	}
	if done == nil || done.Date != "2026-12-24" || len(done.Slots) != 1 || done.Slots[0] != "08:30" {
		t.Fatalf("want day_done in new tz date, got %+v", done)
	}
}

func TestNextAfterEditDSTZone(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, loc) }
	spec := Spec{Mode: "daily", Time: "09:00"}
	ran := []RanOccurrence{{When: at(2026, 10, 31, 9)}}
	got, ok, _, err := NextAfterEdit(spec, spec, "America/New_York", "America/New_York", at(2026, 10, 31, 10), nil, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(utc(2026, 11, 1, 14, 0)) {
		t.Fatalf("want 2026-11-01 09:00 EST = 14:00Z, got %v ok=%v err=%v", got, ok, err)
	}
}

func movedEdit(t *testing.T) (moved Spec, nextDue time.Time, done *DayDone, ran []RanOccurrence) {
	t.Helper()
	until := "08:29"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}}}
	moved = Spec{Mode: "daily", Slots: []Slot{{Time: "17:00"}}}
	ran = []RanOccurrence{{When: taipei(2026, 12, 24, 8, 26)}}
	got, ok, doneOut, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), nil, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 17, 0)) {
		t.Fatalf("setup move: want tomorrow 17:00, got %v ok=%v err=%v", got, ok, err)
	}
	return moved, got, doneOut, ran
}

func TestNextAfterEditSecondEditAfterMoveStillSkips(t *testing.T) {
	old, nextDue, stored, ran := movedEdit(t)
	withHolidays := old
	withHolidays.Holidays = "skip"
	got, ok, _, err := NextAfterEdit(old, withHolidays, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), &nextDue, true, stored, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 26, 17, 0)) {
		t.Fatalf("want 2026-12-26 17:00 (12-25 is a holiday), got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditMoveTwiceStillSkips(t *testing.T) {
	old, nextDue, stored, ran := movedEdit(t)
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "18:00"}}}
	got, ok, _, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), &nextDue, true, stored, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 18, 0)) {
		t.Fatalf("want tomorrow 18:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditMoveTwiceWindowStillSkips(t *testing.T) {
	u1 := "09:00"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:55", Until: &u1}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 56)}}
	u2 := "09:05"
	mid := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00", Until: &u2}}}
	first, ok, stored, err := NextAfterEdit(old, mid, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 9, 1), nil, true, nil, ran, pickLo)
	if err != nil || !ok || !first.Equal(taipei(2026, 12, 25, 9, 0)) {
		t.Fatalf("setup: want tomorrow 09:00, got %v ok=%v err=%v", first, ok, err)
	}
	u3 := "10:15"
	last := Spec{Mode: "daily", Slots: []Slot{{Time: "10:10", Until: &u3}}}
	got, ok, _, err := NextAfterEdit(mid, last, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 9, 3), &first, true, stored, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 10, 10)) {
		t.Fatalf("want tomorrow 10:10, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditMoveDisableEnableStillSkips(t *testing.T) {
	old, nextDue, stored, ran := movedEdit(t)
	got, ok, _, err := NextAfterEdit(old, old, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), &nextDue, false, stored, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 17, 0)) {
		t.Fatalf("want tomorrow 17:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditThreeMovesStillSkipWithLaterSlot(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00"}, {Time: "18:00"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 9, 0)}}
	steps := []string{"09:30", "10:30", "11:30"}
	cur := old
	var stored *DayDone
	var nextDue *time.Time
	nowMin := 10 * 60
	for _, start := range steps {
		nxt := Spec{Mode: "daily", Slots: []Slot{{Time: start}, {Time: "18:00"}}}
		now := taipei(2026, 12, 24, nowMin/60, nowMin%60)
		got, ok, doneOut, err := NextAfterEdit(cur, nxt, "Asia/Taipei", "Asia/Taipei", now, nextDue, true, stored, ran, pickLo)
		if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 18, 0)) {
			t.Fatalf("step to %s: want today 18:00, got %v ok=%v err=%v", start, got, ok, err)
		}
		stored = doneOut
		nextDue = &got
		cur = nxt
		nowMin += 5
	}
	if stored == nil || len(stored.Slots) != 1 || stored.Slots[0] != "11:30" {
		t.Fatalf("want final day_done [11:30], got %+v", stored)
	}
}

func TestNextAfterEditMergedSlotCarriesOver(t *testing.T) {
	until := "18:29"
	spec := Spec{Mode: "daily", Slots: []Slot{{Time: "08:00"}, {Time: "18:00", Until: &until}}}
	nextDue := taipei(2026, 12, 25, 8, 0)
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 0)}}
	got, ok, _, err := NextAfterEdit(spec, spec, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 18, 10), &nextDue, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 8, 0)) {
		t.Fatalf("want tomorrow 08:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditAddedSlotSurvivesSecondEdit(t *testing.T) {
	until := "08:29"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}}}
	added := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}, {Time: "17:00"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 26)}}
	first, ok, stored, err := NextAfterEdit(old, added, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), nil, true, nil, ran, pickLo)
	if err != nil || !ok || !first.Equal(taipei(2026, 12, 24, 17, 0)) {
		t.Fatalf("setup add: want today 17:00, got %v ok=%v err=%v", first, ok, err)
	}
	withHolidays := added
	withHolidays.Holidays = "skip"
	got, ok, _, err := NextAfterEdit(added, withHolidays, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), &first, true, stored, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 17, 0)) {
		t.Fatalf("added slot must still run today, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditDisabledForDaysEnableBeforeSlotRunsToday(t *testing.T) {
	until := "08:29"
	spec := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}}}
	stale := taipei(2026, 12, 21, 8, 26)
	got, ok, _, err := NextAfterEdit(spec, spec, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 7, 0), &stale, false, nil, nil, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 8, 25)) {
		t.Fatalf("want today window start 08:25, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditMoveWithAddedSlotNearestWins(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 9, 0)}}
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "10:30"}, {Time: "20:00"}}}
	got, ok, done, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), nil, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 20, 0)) {
		t.Fatalf("want today 20:00 (10:30 is nearest to ran 09:00), got %v ok=%v err=%v", got, ok, err)
	}
	if done == nil || len(done.Slots) != 1 || done.Slots[0] != "10:30" {
		t.Fatalf("want day_done [10:30], got %+v", done)
	}
}

func TestNextAfterEditMoveWithRemovedSlotNearestWins(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00"}, {Time: "12:00"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 9, 0)}}
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "10:30"}}}
	nextDue := taipei(2026, 12, 24, 12, 0)
	got, ok, _, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), &nextDue, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 10, 30)) {
		t.Fatalf("want tomorrow 10:30, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditLabelsFollowSlot(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00", Label: "in"}, {Time: "15:00", Label: "out"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 9, 0), Label: "in"}}
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "14:00", Label: "out"}, {Time: "18:00", Label: "in"}}}
	nextDue := taipei(2026, 12, 24, 15, 0)
	got, ok, done, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), &nextDue, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 14, 0)) {
		t.Fatalf("want today 14:00 (out runs, in is done), got %v ok=%v err=%v", got, ok, err)
	}
	if done == nil || len(done.Slots) != 1 || done.Slots[0] != "18:00" {
		t.Fatalf("want day_done [18:00], got %+v", done)
	}
}

func TestNextAfterEditLabelSwapDoneFollowsLabel(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00", Label: "A"}, {Time: "18:00", Label: "B"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 9, 0), Label: "A"}}
	swapped := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00", Label: "B"}, {Time: "18:00", Label: "A"}}}
	nextDue := taipei(2026, 12, 24, 18, 0)
	got, ok, done, err := NextAfterEdit(old, swapped, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), &nextDue, true, nil, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 9, 0)) {
		t.Fatalf("want tomorrow 09:00 (18:00 label A is done, 09:00 already passed), got %v ok=%v err=%v", got, ok, err)
	}
	if done == nil || len(done.Slots) != 1 || done.Slots[0] != "18:00" {
		t.Fatalf("want day_done [18:00], got %+v", done)
	}
}

func TestNextAfterEditStaleStoredDoneIgnored(t *testing.T) {
	spec := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00"}}}
	stored := &DayDone{Date: "2026-12-23", Slots: []string{"09:00"}}
	nextDue := taipei(2026, 12, 24, 9, 0)
	got, ok, done, err := NextAfterEdit(spec, spec, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 0), &nextDue, true, stored, nil, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 9, 0)) {
		t.Fatalf("want today 09:00, got %v ok=%v err=%v", got, ok, err)
	}
	if done != nil {
		t.Fatalf("want no day_done written, got %+v", done)
	}
}

func TestNextAfterEditKeptDueSettlesMovedSlot(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00"}, {Time: "15:00"}}}
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "09:30"}, {Time: "15:00"}}}
	due := taipei(2026, 12, 24, 9, 0)
	now := due.Add(10 * time.Second)
	got, ok, done, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", now, &due, true, nil, nil, pickLo)
	if err != nil || !ok || !got.Equal(due) {
		t.Fatalf("want kept due %v, got %v ok=%v err=%v", due, got, ok, err)
	}
	if done == nil || len(done.Slots) != 1 || done.Slots[0] != "09:30" {
		t.Fatalf("kept due must settle mapped slot 09:30, got %+v", done)
	}
}

func TestNextAfterEditOverdueDueSurvivesSecondEditBeforeTick(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00"}, {Time: "15:00"}}}
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "09:30"}, {Time: "15:00"}}}
	due := taipei(2026, 12, 24, 9, 0)
	_, ok, done1, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", due.Add(5*time.Second), &due, true, nil, nil, pickLo)
	if err != nil || !ok {
		t.Fatalf("edit 1: ok=%v err=%v", ok, err)
	}
	moved2 := Spec{Mode: "daily", Slots: []Slot{{Time: "09:30"}, {Time: "16:00"}}}
	now2 := due.Add(12 * time.Second)
	got, ok, done2, err := NextAfterEdit(moved, moved2, "Asia/Taipei", "Asia/Taipei", now2, &due, true, done1, nil, pickLo)
	if err != nil || !ok || !got.Equal(due) {
		t.Fatalf("edit 2 before tick must keep owed due %v, got %v ok=%v err=%v", due, got, ok, err)
	}
	if done2 == nil || len(done2.Slots) != 1 || done2.Slots[0] != "09:30" {
		t.Fatalf("09:30 must stay settled after edit 2, got %+v", done2)
	}
	hit, ok, err := NextExcludingDone(moved2, "Asia/Taipei", now2, done2, pickLo)
	if err != nil || !ok || !hit.When.Equal(taipei(2026, 12, 24, 16, 0)) {
		t.Fatalf("after the owed run the next slot must be 16:00 today, got %v ok=%v err=%v", hit.When, ok, err)
	}
}

func TestNextAfterEditKeptDueWindowSettlesMovedWindow(t *testing.T) {
	u1 := "09:10"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00", Until: &u1}}}
	u2 := "09:30"
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "09:20", Until: &u2}}}
	due := taipei(2026, 12, 24, 9, 2)
	got, ok, done, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 9, 3), &due, true, nil, nil, pickLo)
	if err != nil || !ok || !got.Equal(due) {
		t.Fatalf("want kept due %v, got %v ok=%v err=%v", due, got, ok, err)
	}
	if done == nil || len(done.Slots) != 1 || done.Slots[0] != "09:20" {
		t.Fatalf("want day_done [09:20], got %+v", done)
	}
}

func TestNextAfterEditKeptDueUnchangedSlotNotDoubled(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "09:00"}}}
	withHolidays := old
	withHolidays.Holidays = "skip"
	due := taipei(2026, 12, 24, 9, 0)
	got, ok, done, err := NextAfterEdit(old, withHolidays, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 9, 5), &due, true, nil, nil, pickLo)
	if err != nil || !ok || !got.Equal(due) {
		t.Fatalf("want kept due %v, got %v ok=%v err=%v", due, got, ok, err)
	}
	if done == nil || len(done.Slots) != 1 || done.Slots[0] != "09:00" {
		t.Fatalf("want day_done [09:00], got %+v", done)
	}
}

func TestNextAfterEditLabelOnlyChangeKeepsPick(t *testing.T) {
	until := "08:29"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Label: "A", Until: &until}}}
	relabeled := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Label: "B", Until: &until}}}
	pick := taipei(2026, 12, 24, 8, 28)
	got, ok, _, err := NextAfterEdit(old, relabeled, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), &pick, true, nil, nil, pickHi)
	if err != nil || !ok || !got.Equal(pick) {
		t.Fatalf("label-only change must keep pick %v, got %v ok=%v err=%v", pick, got, ok, err)
	}
}

func TestNextAfterEditInvalidOldTZStillComputes(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "15:00"}}}
	nxt := Spec{Mode: "daily", Slots: []Slot{{Time: "12:00"}}}
	stale := taipei(2026, 12, 25, 15, 0)
	got, ok, done, err := NextAfterEdit(old, nxt, "Mars/Olympus", "Asia/Taipei", taipei(2026, 12, 24, 10, 0), &stale, false, &DayDone{Date: "2026-12-24", Slots: []string{"15:00"}}, nil, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 12, 0)) {
		t.Fatalf("want today 12:00, got %v ok=%v err=%v", got, ok, err)
	}
	if done != nil {
		t.Fatalf("invalid old tz must treat stored day state as empty, got %+v", done)
	}
}
