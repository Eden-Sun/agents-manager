package quota

import (
	"strings"
	"testing"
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
