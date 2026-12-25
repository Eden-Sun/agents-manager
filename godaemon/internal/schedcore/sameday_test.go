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
	got, ok, err := NextAfterEdit(windowSpec(""), windowSpec("skip"), "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), &pick, true, ran, pickLo)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got.In(taipeiLoc(t)).Format("2006-01-02") != "2026-12-28" {
		t.Fatalf("want next workday 2026-12-28, got %v", got)
	}
}

func TestNextAfterEditKeepsValidPick(t *testing.T) {
	pick := taipei(2026, 12, 24, 8, 28)
	got, ok, err := NextAfterEdit(windowSpec(""), windowSpec("skip"), "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), &pick, true, nil, pickHi)
	if err != nil || !ok || !got.Equal(pick) {
		t.Fatalf("want kept pick %v, got %v ok=%v err=%v", pick, got, ok, err)
	}
}

func TestNextAfterEditDisabledIgnoresOldPick(t *testing.T) {
	pick := taipei(2026, 12, 24, 8, 28)
	got, ok, err := NextAfterEdit(windowSpec(""), windowSpec("skip"), "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), &pick, false, nil, pickHi)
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
	got, ok, err := NextAfterEdit(old, old, "Asia/Taipei", "Asia/Taipei", now, nil, true, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 18, 0)) {
		t.Fatalf("want today 18:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditMovedSlotDoesNotRunToday(t *testing.T) {
	until := "08:29"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}}}
	moved := Spec{Mode: "daily", Slots: []Slot{{Time: "17:00"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 26)}}
	got, ok, err := NextAfterEdit(old, moved, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), nil, true, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 17, 0)) {
		t.Fatalf("want tomorrow 17:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditAddedSlotRunsToday(t *testing.T) {
	until := "08:29"
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}}}
	added := Spec{Mode: "daily", Slots: []Slot{{Time: "08:25", Until: &until}, {Time: "17:00"}}}
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 8, 26)}}
	got, ok, err := NextAfterEdit(old, added, "Asia/Taipei", "Asia/Taipei", taipei(2026, 12, 24, 8, 27), nil, true, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 24, 17, 0)) {
		t.Fatalf("want today 17:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditLabelFallbackMapsRanSlot(t *testing.T) {
	old := Spec{Mode: "daily", Slots: []Slot{{Time: "08:00", Label: "A"}, {Time: "18:00", Label: "B"}}}
	now := taipei(2026, 12, 24, 9, 0)
	ran := []RanOccurrence{{When: taipei(2026, 12, 24, 7, 0), Label: "B"}}
	got, ok, err := NextAfterEdit(old, old, "Asia/Taipei", "Asia/Taipei", now, nil, true, ran, pickLo)
	if err != nil || !ok || !got.Equal(taipei(2026, 12, 25, 8, 0)) {
		t.Fatalf("want tomorrow 08:00, got %v ok=%v err=%v", got, ok, err)
	}
}

func TestNextAfterEditTimezoneChangeUsesNewLocalDate(t *testing.T) {
	old := Spec{Mode: "daily", Time: "08:30"}
	now := utc(2026, 12, 24, 1, 0)
	ran := []RanOccurrence{{When: utc(2026, 12, 24, 0, 30)}}
	got, ok, err := NextAfterEdit(old, old, "Asia/Taipei", "UTC", now, nil, true, ran, pickLo)
	if err != nil || !ok || !got.Equal(utc(2026, 12, 25, 8, 30)) {
		t.Fatalf("want tomorrow 08:30 UTC, got %v ok=%v err=%v", got, ok, err)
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
	got, ok, err := NextAfterEdit(spec, spec, "America/New_York", "America/New_York", at(2026, 10, 31, 10), nil, true, ran, pickLo)
	if err != nil || !ok || !got.Equal(utc(2026, 11, 1, 14, 0)) {
		t.Fatalf("want 2026-11-01 09:00 EST = 14:00Z, got %v ok=%v err=%v", got, ok, err)
	}
}
