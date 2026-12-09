package quota

import (
	"strings"
	"testing"
	"time"
)

func TestAResetTimeStringMustParseBeforeItIsAccepted(t *testing.T) {
	at := func(v any) (string, bool) { return UnixToRFC3339(v) }
	expectString := func(v any, want string) {
		t.Helper()
		got, ok := at(v)
		if !ok || got != want {
			t.Errorf("UnixToRFC3339(%#v) = %q, %v; want %q", v, got, ok, want)
		}
	}
	expectNone := func(v any) {
		t.Helper()
		if got, ok := at(v); ok {
			t.Errorf("UnixToRFC3339(%#v) = %q; want none", v, got)
		}
	}
	expectString("2026-09-10T00:26:40Z", "2026-09-10T00:26:40Z")
	expectString("2026-09-10T08:26:40+08:00", "2026-09-10T08:26:40+08:00")
	expectNone("not-a-timestamp")
	expectNone("2026-13-99T99:99:99Z")
	expectNone("")
	expectString(float64(1789000000), "2026-09-10T00:26:40.000Z")
	expectString(float64(1789000000000), "2026-09-10T00:26:40.000Z")
}

func TestAMillisecondTimestampIsNotReadAsSeconds(t *testing.T) {
	at := func(v any) (string, bool) { return UnixToRFC3339(v) }
	expectString := func(v any, want string) {
		t.Helper()
		got, ok := at(v)
		if !ok || got != want {
			t.Errorf("UnixToRFC3339(%#v) = %q, %v; want %q", v, got, ok, want)
		}
	}
	expectString(float64(1789000000), "2026-09-10T00:26:40.000Z")
	expectString(float64(1789000000000), "2026-09-10T00:26:40.000Z")
	expectString(float64(1789000000123), "2026-09-10T00:26:40.123Z")
	expectString("1789000000000", "2026-09-10T00:26:40.000Z")
	expectString("2026-09-10T00:26:40Z", "2026-09-10T00:26:40Z")
	for _, v := range []any{float64(1789000000000), float64(1789000000)} {
		s, ok := at(v)
		if !ok || !strings.HasPrefix(s, "2026-") {
			t.Errorf("%#v -> %q, %v", v, s, ok)
		}
	}
}

func TestParseUTCAcceptsWhatChronoAccepts(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"2026-09-10T08:26:40+08:00", "2026-09-10T00:26:40Z"},
		{"2026-09-10T08:26:40.5+08:00", "2026-09-10T00:26:40.5Z"},
		{"2026-09-10T00:26:40Z", "2026-09-10T00:26:40Z"},
		{"2026-09-10T00:26:40.123Z", "2026-09-10T00:26:40.123Z"},
		{"2026-09-10T00:26:40.123456789Z", "2026-09-10T00:26:40.123456789Z"},
		{"2026-09-10T00:26:40.1234567891Z", "2026-09-10T00:26:40.123456789Z"},
		{"2026-09-10T00:26:40.000000000Z", "2026-09-10T00:26:40Z"},
		{"2026-09-10t00:26:40z", "2026-09-10T00:26:40Z"},
		{"2026-09-10 00:26:40Z", "2026-09-10T00:26:40Z"},
		{"  2026-09-10T00:26:40Z  ", "2026-09-10T00:26:40Z"},
		{"2026-09-10T00:26:40-00:00", "2026-09-10T00:26:40Z"},
	}
	for _, c := range cases {
		got, ok := ParseUTC(c.in)
		if !ok {
			t.Errorf("ParseUTC(%q) rejected; chrono accepts it", c.in)
			continue
		}
		if s := got.Format("2006-01-02T15:04:05.999999999Z"); s != c.want {
			t.Errorf("ParseUTC(%q) = %s, want %s", c.in, s, c.want)
		}
	}
}

func TestParseUTCRejectsWhatChronoRejects(t *testing.T) {
	for _, in := range []string{
		"2026-09-10T00:26:40",
		"2026-9-10T00:26:40Z",
		"2026-09-10T0:26:40Z",
		"2026-09-10T00:26:40,5Z",
		"2026-09-10T00:26:40+24:00",
		"2026-09-10T00:26:40+8:00",
		"2026-02-30T00:26:40Z",
		"not-a-timestamp",
		"",
	} {
		if got, ok := ParseUTC(in); ok {
			t.Errorf("ParseUTC(%q) = %v; chrono rejects it", in, got)
		}
	}
}

func TestParseUTCLeapSecondIsTheInstantRustCompares(t *testing.T) {
	got, ok := ParseUTC("2026-12-31T23:59:60Z")
	if !ok {
		t.Fatal("leap second must parse")
	}
	if want := "2027-01-01T00:00:00Z"; got.Format(time.RFC3339) != want {
		t.Errorf("got %s want %s", got.Format(time.RFC3339), want)
	}
}
