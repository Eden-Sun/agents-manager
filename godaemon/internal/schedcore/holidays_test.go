package schedcore

import (
	"testing"
	"time"
)

func taipei(y int, m time.Month, d, h, mi int) time.Time {
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		panic(err)
	}
	return time.Date(y, m, d, h, mi, 0, 0, loc)
}

func TestWeeklySkipOverChristmas2026(t *testing.T) {
	spec := Spec{Mode: "weekly", Time: "09:00", Weekdays: []uint8{0, 1, 2, 3, 4}, Holidays: "skip"}
	got := mustNext(t, spec, "Asia/Taipei", taipei(2026, 12, 24, 10, 0))
	if !got.Equal(utc(2026, 12, 28, 1, 0)) {
		t.Fatalf("want 2026-12-28 09:00 Taipei, got %v", got)
	}
}

func TestDailySkipOverSpringFestival2027(t *testing.T) {
	spec := Spec{Mode: "daily", Time: "09:00", Holidays: "skip"}
	got := mustNext(t, spec, "Asia/Taipei", taipei(2027, 2, 3, 10, 0))
	if !got.Equal(utc(2027, 2, 11, 1, 0)) {
		t.Fatalf("want 2027-02-11 09:00 Taipei, got %v", got)
	}
}

func TestDailyOnlyFindsNextHoliday(t *testing.T) {
	spec := Spec{Mode: "daily", Time: "09:00", Holidays: "only"}
	got := mustNext(t, spec, "Asia/Taipei", taipei(2026, 12, 25, 10, 0))
	if !got.Equal(utc(2027, 1, 1, 1, 0)) {
		t.Fatalf("want 2027-01-01 09:00 Taipei, got %v", got)
	}
	got = mustNext(t, spec, "Asia/Taipei", taipei(2026, 12, 25, 8, 0))
	if !got.Equal(utc(2026, 12, 25, 1, 0)) {
		t.Fatalf("want same-day holiday slot, got %v", got)
	}
}

func TestDailySkipUsesLocalDateNotUTC(t *testing.T) {
	spec := Spec{Mode: "daily", Time: "00:30", Holidays: "skip"}
	got := mustNext(t, spec, "Asia/Taipei", utc(2026, 12, 24, 15, 30))
	if !got.Equal(utc(2026, 12, 25, 16, 30)) {
		t.Fatalf("want 2026-12-26 00:30 Taipei, got %v", got)
	}
}

func TestHolidayFixedDatesAfterCoveredUntil(t *testing.T) {
	skip := Spec{Mode: "daily", Time: "09:00", Holidays: "skip"}
	got := mustNext(t, skip, "Asia/Taipei", taipei(2027, 12, 31, 10, 0))
	if !got.Equal(utc(2028, 1, 2, 1, 0)) {
		t.Fatalf("want 2028-01-02 (01-01 fixed holiday skipped), got %v", got)
	}
	only := Spec{Mode: "daily", Time: "09:00", Holidays: "only"}
	got = mustNext(t, only, "Asia/Taipei", taipei(2028, 5, 1, 10, 0))
	if !got.Equal(utc(2028, 9, 28, 1, 0)) {
		t.Fatalf("want 2028-09-28 fixed holiday across the long gap, got %v", got)
	}
}

func TestSlotAtOnSkippedAndOnlyDays(t *testing.T) {
	weekly := Spec{Mode: "weekly", Time: "09:00", Weekdays: []uint8{0, 1, 2, 3, 4}, Holidays: "skip"}
	if _, ok, err := SlotAt(weekly, "Asia/Taipei", taipei(2026, 12, 25, 9, 0)); err != nil || ok {
		t.Fatalf("holiday slot must not hit with skip: ok=%v err=%v", ok, err)
	}
	if _, ok, err := SlotAt(weekly, "Asia/Taipei", taipei(2026, 12, 24, 9, 0)); err != nil || !ok {
		t.Fatalf("ordinary weekday slot must hit: ok=%v err=%v", ok, err)
	}
	only := Spec{Mode: "daily", Time: "09:00", Holidays: "only"}
	if _, ok, err := SlotAt(only, "Asia/Taipei", taipei(2026, 12, 25, 9, 0)); err != nil || !ok {
		t.Fatalf("holiday slot must hit with only: ok=%v err=%v", ok, err)
	}
	if _, ok, err := SlotAt(only, "Asia/Taipei", taipei(2026, 12, 24, 9, 0)); err != nil || ok {
		t.Fatalf("ordinary day must not hit with only: ok=%v err=%v", ok, err)
	}
}

func TestRandomRangeRespectsHolidays(t *testing.T) {
	until := "09:00"
	pickLo := func(lo, hi int64) int64 { return lo }
	skip := Spec{Mode: "daily", Slots: []Slot{{Time: "08:55", Until: &until}}, Holidays: "skip"}
	hit, ok, err := NextSlotAfterWith(skip, "Asia/Taipei", taipei(2026, 12, 24, 9, 30), pickLo)
	if err != nil || !ok || !hit.When.Equal(utc(2026, 12, 26, 0, 55)) {
		t.Fatalf("skip must jump the 12-25 holiday window: hit=%v ok=%v err=%v", hit.When, ok, err)
	}
	only := Spec{Mode: "daily", Slots: []Slot{{Time: "08:55", Until: &until}}, Holidays: "only"}
	hit, ok, err = NextSlotAfterWith(only, "Asia/Taipei", taipei(2026, 12, 24, 9, 30), pickLo)
	if err != nil || !ok || !hit.When.Equal(utc(2026, 12, 25, 0, 55)) {
		t.Fatalf("only must land in the 12-25 holiday window: hit=%v ok=%v err=%v", hit.When, ok, err)
	}
	if _, ok, err := SlotAt(only, "Asia/Taipei", taipei(2026, 12, 25, 8, 57)); err != nil || !ok {
		t.Fatalf("range on a holiday must hit with only: ok=%v err=%v", ok, err)
	}
	if _, ok, err := SlotAt(skip, "Asia/Taipei", taipei(2026, 12, 25, 8, 57)); err != nil || ok {
		t.Fatalf("range on a holiday must not hit with skip: ok=%v err=%v", ok, err)
	}
}

func TestHolidaysValidation(t *testing.T) {
	now := utc(2026, 12, 1, 0, 0)
	anchor := now
	bad := []Spec{
		{Mode: "weekly", Time: "09:00", Weekdays: []uint8{0}, Holidays: "only"},
		{Mode: "weekly", Time: "09:00", Weekdays: []uint8{0}, Holidays: "always"},
		{Mode: "daily", Time: "09:00", Holidays: "always"},
		{Mode: "once", At: "2027-01-05T09:00", Holidays: "skip"},
		{Mode: "once", At: "2027-01-05T09:00", Holidays: "only"},
		{Mode: "once", At: "2027-01-05T09:00", Holidays: "always"},
		{Mode: "interval", EverySecs: 3600, Anchor: &anchor, Holidays: "skip"},
		{Mode: "interval", EverySecs: 3600, Anchor: &anchor, Holidays: "only"},
		{Mode: "interval", EverySecs: 3600, Anchor: &anchor, Holidays: "always"},
	}
	for i, spec := range bad {
		if _, _, err := ValidateAndFirst(spec, "Asia/Taipei", now); err == nil {
			t.Fatalf("case %d (%s/%s): want error", i, spec.Mode, spec.Holidays)
		}
	}
	good := []Spec{
		{Mode: "daily", Time: "09:00", Holidays: "skip"},
		{Mode: "daily", Time: "09:00", Holidays: "only"},
		{Mode: "daily", Time: "09:00"},
		{Mode: "weekly", Time: "09:00", Weekdays: []uint8{0, 1, 2, 3, 4}, Holidays: "skip"},
		{Mode: "weekly", Time: "09:00", Weekdays: []uint8{0, 1, 2, 3, 4}},
	}
	for i, spec := range good {
		if _, ok, err := ValidateAndFirst(spec, "Asia/Taipei", now); err != nil || !ok {
			t.Fatalf("case %d (%s/%s): ok=%v err=%v", i, spec.Mode, spec.Holidays, ok, err)
		}
	}
}

func TestHolidayTableAndFixedFallback(t *testing.T) {
	days := Holidays()
	if len(days) != 46 {
		t.Fatalf("want 46 table days, got %d", len(days))
	}
	if days[0].Date != "2026-01-01" || days[0].Name != "開國紀念日" {
		t.Fatalf("first day: %+v", days[0])
	}
	if days[21].Date != "2026-12-25" || days[21].Name != "行憲紀念日" {
		t.Fatalf("christmas day: %+v", days[21])
	}
	if days[45].Date != "2027-12-31" || days[45].Name != "補假" {
		t.Fatalf("last day: %+v", days[45])
	}
	for i := 1; i < len(days); i++ {
		if days[i-1].Date >= days[i].Date {
			t.Fatalf("days not sorted at %d: %s >= %s", i, days[i-1].Date, days[i].Date)
		}
	}
	cases := map[string]bool{
		"2026-02-20": true,
		"2026-12-26": false,
		"2027-02-04": true,
		"2027-02-11": false,
		"2028-10-10": true,
		"2028-06-19": false,
		"2028-01-02": false,
	}
	for date, want := range cases {
		if got := IsHolidayDate(date); got != want {
			t.Fatalf("IsHolidayDate(%s) = %v, want %v", date, got, want)
		}
	}
}
