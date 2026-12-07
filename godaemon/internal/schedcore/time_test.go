package schedcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func utc(y int, m time.Month, d, h, mi int) time.Time {
	return time.Date(y, m, d, h, mi, 0, 0, time.UTC)
}

func mustNext(t *testing.T, spec Spec, tz string, after time.Time) time.Time {
	t.Helper()
	when, ok, err := NextAfter(spec, tz, after)
	if err != nil || !ok {
		t.Fatalf("want next, got ok=%v err=%v", ok, err)
	}
	return when
}

func TestOnceIsConvertedFromLocalZone(t *testing.T) {
	when, ok, err := ValidateAndFirst(Spec{Mode: "once", At: "2026-10-20T09:00"}, "Asia/Taipei", utc(2026, 10, 13, 0, 0))
	if err != nil || !ok || !when.Equal(utc(2026, 10, 20, 1, 0)) {
		t.Fatalf("got %v %v %v", when, ok, err)
	}
}

func TestOnceInThePastIsRejected(t *testing.T) {
	_, _, err := ValidateAndFirst(Spec{Mode: "once", At: "2026-10-01T09:00"}, "Asia/Taipei", utc(2026, 10, 13, 0, 0))
	if err == nil {
		t.Fatal("want error")
	}
}

func TestOnceInDSTGapIsRejected(t *testing.T) {
	_, _, err := ValidateAndFirst(Spec{Mode: "once", At: "2026-03-08T02:30"}, "America/New_York", utc(2026, 1, 1, 0, 0))
	if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("got %v", err)
	}
}

func TestOnceInDSTOverlapTakesEarlier(t *testing.T) {
	when, _, err := ValidateAndFirst(Spec{Mode: "once", At: "2026-11-01T01:30"}, "America/New_York", utc(2026, 10, 1, 0, 0))
	if err != nil || !when.Equal(utc(2026, 11, 1, 5, 30)) {
		t.Fatalf("got %v %v", when, err)
	}
}

func TestIntervalIsAnchoredNotDrifting(t *testing.T) {
	anchor := utc(2026, 10, 13, 0, 0)
	spec := Spec{Mode: "interval", EverySecs: 3600, Anchor: &anchor}
	if got := mustNext(t, spec, "UTC", utc(2026, 10, 13, 0, 0)); !got.Equal(utc(2026, 10, 13, 1, 0)) {
		t.Fatal(got)
	}
	if got := mustNext(t, spec, "UTC", utc(2026, 10, 13, 1, 20)); !got.Equal(utc(2026, 10, 13, 2, 0)) {
		t.Fatal(got)
	}
}

func TestIntervalBeforeAnchorBySubSecondReturnsAnchor(t *testing.T) {
	anchor := utc(2026, 10, 13, 0, 0)
	spec := Spec{Mode: "interval", EverySecs: 3600, Anchor: &anchor}
	if got := mustNext(t, spec, "UTC", anchor.Add(-500*time.Millisecond)); !got.Equal(anchor) {
		t.Fatal(got)
	}
	if got := mustNext(t, spec, "UTC", anchor.Add(500*time.Millisecond)); !got.Equal(utc(2026, 10, 13, 1, 0)) {
		t.Fatal(got)
	}
}

func TestExtremeIntervalIsRejectedWithoutPanic(t *testing.T) {
	anchor := utc(2026, 10, 13, 0, 0)
	for _, every := range []int64{1<<63 - 1, MaxIntervalSecs + 1, MinIntervalSecs - 1} {
		spec := Spec{Mode: "interval", EverySecs: every, Anchor: &anchor}
		if _, _, err := ValidateAndFirst(spec, "UTC", anchor); err == nil {
			t.Fatalf("every=%d must be rejected", every)
		}
	}
}

func TestIntervalOverflowingDateRangeIsAnErrorNotAPanic(t *testing.T) {
	anchor := time.Unix(maxUnixSecs-86400, 0).UTC()
	spec := Spec{Mode: "interval", EverySecs: MaxIntervalSecs, Anchor: &anchor}
	if _, _, err := NextAfter(spec, "UTC", anchor.Add(time.Hour)); err == nil {
		t.Fatal("want overflow error")
	}
}

func TestDailyRespectsLocalWallClockAcrossDST(t *testing.T) {
	spec := Spec{Mode: "daily", Time: "09:00"}
	tz := "America/New_York"
	if got := mustNext(t, spec, tz, utc(2026, 3, 7, 14, 0)); !got.Equal(utc(2026, 3, 8, 13, 0)) {
		t.Fatal(got)
	}
	if got := mustNext(t, spec, tz, utc(2026, 3, 9, 13, 0)); !got.Equal(utc(2026, 3, 10, 13, 0)) {
		t.Fatal(got)
	}
	if got := mustNext(t, spec, tz, utc(2026, 3, 14, 13, 0)); !got.Equal(utc(2026, 3, 15, 13, 0)) {
		t.Fatal(got)
	}
}

func TestDailySkipsNonexistentLocalTimeAndDoesNotDoubleRunOverlap(t *testing.T) {
	spec := Spec{Mode: "daily", Time: "02:30"}
	if got := mustNext(t, spec, "America/New_York", utc(2026, 3, 8, 6, 0)); !got.Equal(utc(2026, 3, 9, 6, 30)) {
		t.Fatal(got)
	}
	spec = Spec{Mode: "daily", Time: "01:30"}
	if got := mustNext(t, spec, "America/New_York", utc(2026, 11, 1, 5, 30)); !got.Equal(utc(2026, 11, 2, 6, 30)) {
		t.Fatal(got)
	}
}

func TestWeeklyPicksNextSelectedWeekday(t *testing.T) {
	spec := Spec{Mode: "weekly", Time: "09:00", Weekdays: []uint8{0, 4}}
	if got := mustNext(t, spec, "Asia/Taipei", utc(2026, 10, 13, 2, 0)); !got.Equal(utc(2026, 10, 16, 1, 0)) {
		t.Fatal(got)
	}
}

func TestWeeklyRejectsEmptyOrBadWeekday(t *testing.T) {
	for _, wd := range [][]uint8{nil, {7}} {
		if _, _, err := ValidateAndFirst(Spec{Mode: "weekly", Time: "09:00", Weekdays: wd}, "UTC", utc(2026, 1, 1, 0, 0)); err == nil {
			t.Fatalf("weekdays %v must be rejected", wd)
		}
	}
}

func TestUnknownZoneAndModeAreRejected(t *testing.T) {
	if _, _, err := ValidateAndFirst(Spec{Mode: "daily", Time: "09:00"}, "Mars/Olympus", utc(2026, 1, 1, 0, 0)); err == nil {
		t.Fatal("unknown zone must be rejected")
	}
	if _, _, err := ValidateAndFirst(Spec{Mode: "cron"}, "UTC", utc(2026, 1, 1, 0, 0)); err == nil {
		t.Fatal("unknown mode must be rejected")
	}
	if _, _, err := ValidateAndFirst(Spec{Mode: "daily", Time: "09:00"}, "Local", utc(2026, 1, 1, 0, 0)); err == nil {
		t.Fatal("Local must be rejected")
	}
}

func TestTimeFormatsAcceptShortForms(t *testing.T) {
	for in, want := range map[string]time.Duration{"9:00": 9 * time.Hour, "08:30": 8*time.Hour + 30*time.Minute, "18:05:07": 18*time.Hour + 5*time.Minute + 7*time.Second} {
		got, err := parseTOD(in)
		if err != nil || got != want {
			t.Fatalf("%s: got %s %v", in, got, err)
		}
	}
	for _, bad := range []string{"24:00", "09:60", "xx", "9:00:xx", "09:00:", "09:00:00."} {
		if _, err := parseTOD(bad); err == nil {
			t.Fatalf("%s must fail", bad)
		}
	}
}

func TestTimeFormatsMatchChronoWhitespaceAndFraction(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"09 : 00":             9 * time.Hour,
		" 09:00 ":             9 * time.Hour,
		"09:00:00.5":          9*time.Hour + 500*time.Millisecond,
		"09:00:00.123456789":  9*time.Hour + 123456789,
		"09:00:00.1234567891": 9*time.Hour + 123456789,
	} {
		got, err := parseTOD(in)
		if err != nil || got != want {
			t.Fatalf("%q: got %s %v want %s", in, got, err, want)
		}
	}
}

func TestLocalDateTimeRequiresSecondsAndAcceptsFraction(t *testing.T) {
	when, err := parseLocal("2026-10-20T09:00:00.5")
	if err != nil || when.Nanosecond() != 500000000 || when.Second() != 0 {
		t.Fatalf("fraction: %v %v", when, err)
	}
	when, err = parseLocal("2026-10-20T09:00")
	if err != nil || !when.Equal(utc(2026, 10, 20, 9, 0)) {
		t.Fatalf("16-char form gets :00: %v %v", when, err)
	}
	for _, bad := range []string{"2026-1-1T9:00", "2026-10-20 09:00:00", "2026-10-20T09:00:00.", " 2026-10-20T09:00"} {
		if _, err := parseLocal(bad); err == nil {
			t.Fatalf("%q must fail", bad)
		}
	}
}

func TestIntervalKeepsAnchorSubSecond(t *testing.T) {
	anchor := time.Date(2026, 10, 13, 0, 0, 0, 500000000, time.UTC)
	spec := Spec{Mode: "interval", EverySecs: 3600, Anchor: &anchor}
	got := mustNext(t, spec, "UTC", anchor.Add(100*time.Millisecond))
	want := time.Date(2026, 10, 13, 1, 0, 0, 500000000, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("got %s want %s", got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}

func TestDailyFractionalTimeKeepsNanoseconds(t *testing.T) {
	got := mustNext(t, Spec{Mode: "daily", Time: "09:00:00.5"}, "Asia/Taipei", utc(2026, 10, 13, 0, 0))
	if !got.Equal(time.Date(2026, 10, 13, 1, 0, 0, 500000000, time.UTC)) {
		t.Fatalf("got %s", got.Format(time.RFC3339Nano))
	}
}

func TestOneSecondRangeHitsBothEndpoints(t *testing.T) {
	spec := rangeSpec("08:59:59", "09:00:00")
	after := utc(2026, 11, 9, 0, 0)
	lo := utc(2026, 11, 9, 0, 59).Add(59 * time.Second)
	hi := utc(2026, 11, 9, 1, 0)
	atLo, _, _ := NextSlotAfterWith(spec, "Asia/Taipei", after, pickFunc(func(l, _ int64) int64 { return l }))
	atHi, _, _ := NextSlotAfterWith(spec, "Asia/Taipei", after, pickFunc(func(_, h int64) int64 { return h }))
	if !atLo.When.Equal(lo) || !atHi.When.Equal(hi) {
		t.Fatalf("lo %s hi %s", atLo.When, atHi.When)
	}
	sawLo, sawHi := false, false
	for range 200 {
		hit, _, err := NextSlotAfter(spec, "Asia/Taipei", after)
		if err != nil {
			t.Fatal(err)
		}
		sawLo = sawLo || hit.When.Equal(lo)
		sawHi = sawHi || hit.When.Equal(hi)
	}
	if !sawLo || !sawHi {
		t.Fatalf("random draws must reach both ends: lo=%v hi=%v", sawLo, sawHi)
	}
}

func slotSpec(tod string, slots ...Slot) Spec {
	return Spec{Mode: "daily", Time: tod, Slots: slots}
}

func TestMultiSlotDailyPicksEarliestAndLabelsIt(t *testing.T) {
	spec := slotSpec("08:30", Slot{Time: "08:30", Label: "上班"}, Slot{Time: "18:05", Label: "下班"})
	hit := mustSlotHit(t, spec, "Asia/Taipei", utc(2026, 11, 9, 2, 0))
	if !hit.When.Equal(utc(2026, 11, 9, 10, 5)) || hit.Label != "下班" {
		t.Fatalf("got %+v", hit)
	}
	if got := mustNext(t, spec, "Asia/Taipei", utc(2026, 11, 9, 10, 5)); !got.Equal(utc(2026, 11, 10, 0, 30)) {
		t.Fatal(got)
	}
	label, ok, err := SlotLabelAt(spec, "Asia/Taipei", utc(2026, 11, 9, 0, 30))
	if err != nil || !ok || label != "上班" {
		t.Fatalf("got %q %v %v", label, ok, err)
	}
	if _, ok, _ := SlotLabelAt(spec, "Asia/Taipei", utc(2026, 11, 9, 0, 31)); ok {
		t.Fatal("00:31 UTC is not a trigger time")
	}
}

func mustSlotHit(t *testing.T, spec Spec, tz string, after time.Time) Hit {
	t.Helper()
	h, ok, err := NextSlotAfter(spec, tz, after)
	if err != nil || !ok {
		t.Fatalf("want hit, got ok=%v err=%v", ok, err)
	}
	return h
}

func TestMultiSlotWeeklyAppliesWeekdaysToEverySlot(t *testing.T) {
	spec := Spec{Mode: "weekly", Time: "08:30", Weekdays: []uint8{0}, Slots: []Slot{{Time: "08:30", Label: "上班"}, {Time: "18:05", Label: "下班"}}}
	hit := mustSlotHit(t, spec, "Asia/Taipei", utc(2026, 11, 9, 10, 5))
	if !hit.When.Equal(utc(2026, 11, 16, 0, 30)) || hit.Label != "上班" {
		t.Fatalf("got %+v", hit)
	}
	label, ok, _ := SlotLabelAt(spec, "Asia/Taipei", utc(2026, 11, 9, 10, 5))
	if !ok || label != "下班" {
		t.Fatalf("got %q", label)
	}
}

func TestLegacySpecJSONWithoutSlotsReadsAsOneUnlabeledSlot(t *testing.T) {
	var spec Spec
	if err := json.Unmarshal([]byte(`{"mode":"daily","time":"09:00"}`), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Mode != "daily" || spec.Time != "09:00" || len(spec.Slots) != 0 {
		t.Fatalf("got %+v", spec)
	}
	hit := mustSlotHit(t, spec, "UTC", utc(2026, 1, 1, 0, 0))
	if !hit.When.Equal(utc(2026, 1, 1, 9, 0)) || hit.Label != "" {
		t.Fatalf("got %+v", hit)
	}
	label, ok, _ := SlotLabelAt(spec, "UTC", utc(2026, 1, 1, 9, 0))
	if !ok || label != "" {
		t.Fatalf("got %q %v", label, ok)
	}
}

func TestSlotsRejectDuplicatesTooManyAndLongLabels(t *testing.T) {
	dup := slotSpec("08:30", Slot{Time: "08:30", Label: "a"}, Slot{Time: "08:30:00", Label: "b"})
	if _, _, err := ValidateAndFirst(dup, "UTC", utc(2026, 1, 1, 0, 0)); err == nil {
		t.Fatal("duplicate must fail")
	}
	var many []Slot
	for i := 0; i <= MaxSlots; i++ {
		many = append(many, Slot{Time: fmt.Sprintf("%02d:00", i)})
	}
	if _, _, err := ValidateAndFirst(slotSpec("00:00", many...), "UTC", utc(2026, 1, 1, 0, 0)); err == nil {
		t.Fatal("too many slots must fail")
	}
	long := slotSpec("09:00", Slot{Time: "09:00", Label: strings.Repeat("字", MaxSlotLabelChars+1)})
	if _, _, err := ValidateAndFirst(long, "UTC", utc(2026, 1, 1, 0, 0)); err == nil {
		t.Fatal("long label must fail")
	}
}

func rangeSlot(tod, until string) Slot {
	return Slot{Time: tod, Until: &until}
}

func rangeSpec(tod, until string) Spec {
	return Spec{Mode: "daily", Time: tod, Slots: []Slot{rangeSlot(tod, until)}}
}

func pickFunc(f func(lo, hi int64) int64) Picker {
	return Picker(f)
}

func TestRangeDrawStaysInsideWindowAndCoversItUniformly(t *testing.T) {
	spec := rangeSpec("08:55", "09:00")
	after := utc(2026, 11, 9, 0, 0)
	lo := utc(2026, 11, 9, 0, 55).Unix()
	hi := utc(2026, 11, 9, 1, 0).Unix()

	atLo, _, _ := NextSlotAfterWith(spec, "Asia/Taipei", after, pickFunc(func(lo, _ int64) int64 { return lo }))
	atHi, _, _ := NextSlotAfterWith(spec, "Asia/Taipei", after, pickFunc(func(_, hi int64) int64 { return hi }))
	if atLo.When.Unix() != lo || atHi.When.Unix() != hi {
		t.Fatalf("bounds: %v %v", atLo.When, atHi.When)
	}

	var buckets [5]int
	for range 2000 {
		hit := mustSlotHit(t, spec, "Asia/Taipei", after)
		u := hit.When.Unix()
		if u < lo || u > hi {
			t.Fatalf("draw %v outside window", hit.When)
		}
		buckets[min(int((u-lo)*5/301), 4)]++
	}
	for i, c := range buckets {
		if c <= 250 {
			t.Fatalf("bucket %d too small: %v", i, buckets)
		}
	}
}

func TestRangePickGetsWholeWindowAndIsClamped(t *testing.T) {
	spec := rangeSpec("08:55", "09:00")
	var gotLo, gotHi int64
	hit, ok, err := NextSlotAfterWith(spec, "Asia/Taipei", utc(2026, 11, 9, 0, 0), pickFunc(func(lo, hi int64) int64 {
		gotLo, gotHi = lo, hi
		return 1 << 62
	}))
	if err != nil || !ok {
		t.Fatal(err)
	}
	if gotLo != utc(2026, 11, 9, 0, 55).Unix() || gotHi != utc(2026, 11, 9, 1, 0).Unix() {
		t.Fatalf("window %d..%d", gotLo, gotHi)
	}
	if !hit.When.Equal(utc(2026, 11, 9, 1, 0)) {
		t.Fatal(hit.When)
	}
}

func TestRangeCreatedInsideWindowOnlyDrawsFromRemainder(t *testing.T) {
	spec := rangeSpec("08:55", "09:00")
	after := utc(2026, 11, 9, 0, 58)
	var gotLo, gotHi int64
	_, _, err := NextSlotAfterWith(spec, "Asia/Taipei", after, pickFunc(func(lo, hi int64) int64 {
		gotLo, gotHi = lo, hi
		return lo
	}))
	if err != nil {
		t.Fatal(err)
	}
	if gotLo != after.Unix()+1 || gotHi != utc(2026, 11, 9, 1, 0).Unix() {
		t.Fatalf("window %d..%d", gotLo, gotHi)
	}
}

func TestRangeRedrawsOnNextDayAfterWindowCloses(t *testing.T) {
	spec := rangeSpec("08:55", "09:00")
	for _, after := range []time.Time{utc(2026, 11, 9, 1, 0), utc(2026, 11, 9, 5, 0)} {
		hit, _, _ := NextSlotAfterWith(spec, "Asia/Taipei", after, pickFunc(func(lo, _ int64) int64 { return lo }))
		if !hit.When.Equal(utc(2026, 11, 10, 0, 55)) {
			t.Fatal(hit.When)
		}
	}
	a, _, _ := NextSlotAfterWith(spec, "Asia/Taipei", utc(2026, 11, 9, 5, 0), pickFunc(func(lo, _ int64) int64 { return lo + 10 }))
	b, _, _ := NextSlotAfterWith(spec, "Asia/Taipei", utc(2026, 11, 10, 5, 0), pickFunc(func(lo, _ int64) int64 { return lo + 20 }))
	if !a.When.Equal(utc(2026, 11, 10, 0, 55).Add(10*time.Second)) || !b.When.Equal(utc(2026, 11, 11, 0, 55).Add(20*time.Second)) {
		t.Fatalf("got %v %v", a.When, b.When)
	}
}

func TestSlotAtReportsWindowEndForDrawnTimeAndNothingOutside(t *testing.T) {
	spec := rangeSpec("08:55", "09:00")
	hit, ok, err := SlotAt(spec, "Asia/Taipei", utc(2026, 11, 9, 0, 57))
	if err != nil || !ok || !hit.End.Equal(utc(2026, 11, 9, 1, 0)) {
		t.Fatalf("got %+v %v %v", hit, ok, err)
	}
	if _, ok, _ := SlotAt(spec, "Asia/Taipei", utc(2026, 11, 9, 1, 1)); ok {
		t.Fatal("01:01 UTC is outside the window")
	}
}

func TestRangeValidationErrorsCarryCodes(t *testing.T) {
	code := func(spec Spec) string {
		_, _, err := ValidateAndFirst(spec, "UTC", utc(2026, 1, 1, 0, 0))
		var re *RangeError
		if errors.As(err, &re) {
			return re.Code
		}
		return ""
	}
	cases := map[string]Spec{
		"slot_range_not_after_start": rangeSpec("09:00", "09:00"),
		"slot_range_too_long":        rangeSpec("09:00", "21:00:01"),
		"slot_until_invalid":         rangeSpec("09:00", "xx"),
	}
	for want, spec := range cases {
		if got := code(spec); got != want {
			t.Fatalf("want %s, got %q", want, got)
		}
	}
	if code(rangeSpec("09:00", "08:00")) != "slot_range_not_after_start" {
		t.Fatal("reversed window must be rejected")
	}
	if _, _, err := ValidateAndFirst(rangeSpec("09:00", "21:00"), "UTC", utc(2026, 1, 1, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ValidateAndFirst(rangeSpec("00:00", "23:59:59"), "UTC", utc(2026, 1, 1, 0, 0)); err == nil {
		t.Fatal("window longer than 12 hours must fail")
	}
}

func TestSlotsWithoutUntilSerializeUnchangedAndBehaveAsBefore(t *testing.T) {
	spec := slotSpec("09:00", Slot{Time: "09:00", Label: "上班"})
	if got := mustNext(t, spec, "UTC", utc(2026, 1, 1, 0, 0)); !got.Equal(utc(2026, 1, 1, 9, 0)) {
		t.Fatal(got)
	}
	hit, ok, err := SlotAt(spec, "UTC", utc(2026, 1, 1, 9, 0))
	if err != nil || !ok || hit.Label != "上班" || !hit.End.Equal(utc(2026, 1, 1, 9, 0)) {
		t.Fatalf("got %+v %v %v", hit, ok, err)
	}
	b, _ := json.Marshal(spec)
	if strings.Contains(string(b), "until") {
		t.Fatalf("until leaked: %s", b)
	}
}

func TestRangeMixesWithFixedSlotsAndWeeklyDays(t *testing.T) {
	spec := Spec{Mode: "weekly", Time: "08:30", Weekdays: []uint8{0}, Slots: []Slot{{Time: "08:30", Label: "上班"}, rangeSlot("18:00", "18:10")}}
	zero := func(lo, _ int64) int64 { return lo }
	hit, _, _ := NextSlotAfterWith(spec, "Asia/Taipei", utc(2026, 11, 9, 2, 0), pickFunc(zero))
	if !hit.When.Equal(utc(2026, 11, 9, 10, 0)) || hit.Label != "" {
		t.Fatalf("got %+v", hit)
	}
	hit, _, _ = NextSlotAfterWith(spec, "Asia/Taipei", utc(2026, 11, 9, 10, 10), pickFunc(zero))
	if !hit.When.Equal(utc(2026, 11, 16, 0, 30)) || hit.Label != "上班" {
		t.Fatalf("got %+v", hit)
	}
}
