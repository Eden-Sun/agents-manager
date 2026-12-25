package schedules

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func TestEncodeSpecWithoutHolidaysStaysByteIdentical(t *testing.T) {
	got, err := encodeSpec(schedcore.Spec{Mode: "daily", Time: "09:00"})
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"mode":"daily","time":"09:00","slots":[]}` {
		t.Fatalf("daily without holidays = %s", got)
	}
	got, err = encodeSpec(schedcore.Spec{Mode: "weekly", Time: "09:00"})
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"mode":"weekly","time":"09:00","weekdays":[],"slots":[]}` {
		t.Fatalf("weekly without holidays = %s", got)
	}
}

func TestEncodeSpecWithHolidaysRoundTrips(t *testing.T) {
	for _, mode := range []string{"daily", "weekly"} {
		spec := schedcore.Spec{Mode: mode, Time: "09:00", Holidays: "skip"}
		if mode == "weekly" {
			spec.Weekdays = []uint8{0, 1, 2, 3, 4}
		}
		got, err := encodeSpec(spec)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(got, `,"holidays":"skip"}`) {
			t.Fatalf("%s with skip = %s", mode, got)
		}
		var back schedcore.Spec
		if err := serdejson.UnmarshalStringWithOptions(got, &back, specOpts); err != nil {
			t.Fatal(err)
		}
		if back.Holidays != "skip" {
			t.Fatalf("decoded holidays = %q, want skip", back.Holidays)
		}
		again, err := encodeSpec(back)
		if err != nil {
			t.Fatal(err)
		}
		if again != got {
			t.Fatalf("round trip drift:\n got %s\nwant %s", again, got)
		}
	}
}

func TestCreateFingerprintUnchangedWithoutHolidays(t *testing.T) {
	a := dailyInput("早報", "b2", "khol1")
	b := dailyInput("早報", "b2", "khol1")
	fa, err := createFingerprint(a)
	if err != nil {
		t.Fatal(err)
	}
	fb, err := createFingerprint(b)
	if err != nil {
		t.Fatal(err)
	}
	if fa != fb || strings.Contains(fa, "holidays") {
		t.Fatalf("fingerprint without holidays must stay identical and key-free: %s vs %s", fa, fb)
	}
	c := dailyInput("早報", "b2", "khol1")
	c.Spec.Holidays = strPtr("skip")
	fc, err := createFingerprint(c)
	if err != nil {
		t.Fatal(err)
	}
	if fc == fa || !strings.Contains(fc, "holidays") {
		t.Fatalf("fingerprint with holidays must differ and carry the key: %s", fc)
	}
}

func TestCreateRejectsInvalidHolidayModes(t *testing.T) {
	a, _, _, _ := newAPI(t, apiSeed)
	cases := []CreateInput{}
	weekly := dailyInput("w", "b2", "khol2")
	weekly.Spec = SpecIn{Mode: "weekly", Time: strPtr("09:00"), Weekdays: &[]uint8{0}, Holidays: strPtr("only")}
	cases = append(cases, weekly)
	once := dailyInput("o", "b2", "khol3")
	once.Spec = SpecIn{Mode: "once", At: strPtr("2028-01-05T09:00"), Holidays: strPtr("skip")}
	cases = append(cases, once)
	interval := dailyInput("i", "b2", "khol4")
	every := int64(3600)
	interval.Spec = SpecIn{Mode: "interval", EverySecs: &every, Holidays: strPtr("only")}
	cases = append(cases, interval)
	bogus := dailyInput("b", "b2", "khol5")
	bogus.Spec.Holidays = strPtr("always")
	cases = append(cases, bogus)
	for i, in := range cases {
		_, e := a.Create(context.Background(), "p1", in)
		if e == nil || e.Status != http.StatusBadRequest {
			t.Fatalf("case %d (%s): got %+v, want 400", i, in.Spec.Mode, e)
		}
	}
}

func TestHolidaysRoundTripPatchOffAndRebind(t *testing.T) {
	a, _, store, _ := newAPI(t, apiSeed)
	in := dailyInput("假日跳過", "b2", "khol6")
	in.Spec.Holidays = strPtr("skip")
	s := mustCreate(t, a, in)
	v, e := a.View(context.Background(), s.ID)
	if e != nil {
		t.Fatal(e)
	}
	specView, _ := v["spec"].(map[string]any)
	if specView["holidays"] != "skip" {
		t.Fatalf("view spec must carry holidays=skip: %+v", specView)
	}
	row := getSched(t, store, s.ID)
	if !strings.Contains(row.SpecJSON, `"holidays":"skip"`) {
		t.Fatalf("stored spec_json must carry holidays: %s", row.SpecJSON)
	}
	if _, e := a.Rebind(context.Background(), "p1", []string{s.ID}, "b3"); e != nil {
		t.Fatalf("rebind: %v", e)
	}
	if got := getSched(t, store, s.ID); !strings.Contains(got.SpecJSON, `"holidays":"skip"`) {
		t.Fatalf("rebind must keep holidays: %s", got.SpecJSON)
	}
	off := SpecIn{Mode: "daily", Time: strPtr("09:00")}
	pv, e := a.Patch(context.Background(), s.ID, PatchInput{Spec: &off})
	if e != nil {
		t.Fatalf("patch: %v %v", e.Status, e.Body)
	}
	patchSpec, _ := pv["spec"].(map[string]any)
	if _, present := patchSpec["holidays"]; present {
		t.Fatalf("patch without holidays must turn it off: %+v", patchSpec)
	}
	if got := getSched(t, store, s.ID); strings.Contains(got.SpecJSON, "holidays") {
		t.Fatalf("stored spec_json must drop holidays after patch: %s", got.SpecJSON)
	}
}
