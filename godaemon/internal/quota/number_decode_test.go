package quota

import (
	"math"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func decodedValue(t *testing.T, raw string) any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestStatuslineReadsNumbersAsTheDaemonDecodesThem(t *testing.T) {
	at := func(secs int64, ms int64) string {
		return FormatTime(time.Unix(secs, ms*int64(time.Millisecond)).UTC())
	}
	cases := []struct {
		name  string
		raw   string
		used  float64
		reset *string
	}{
		{"integer used and seconds", `{"used_percentage":3,"resets_at":1788650185}`, 3, ptr(at(1788650185, 0))},
		{"decimal used", `{"used_percentage":3.5,"resets_at":1788650185}`, 3.5, ptr(at(1788650185, 0))},
		{"negative used passes through as Rust does", `{"used_percentage":-1,"resets_at":1788650185}`, -1, ptr(at(1788650185, 0))},
		{"huge used passes through", `{"used_percentage":1e308,"resets_at":1788650185}`, 1e308, ptr(at(1788650185, 0))},
		{"milliseconds are recognised", `{"used_percentage":3,"resets_at":1788650185123}`, 3, ptr(at(1788650185, 123))},
		{"exponent seconds truncate", `{"used_percentage":3,"resets_at":1.788650185e9}`, 3, ptr(at(1788650185, 0))},
		{"fractional seconds truncate", `{"used_percentage":3,"resets_at":1788650185.9}`, 3, ptr(at(1788650185, 0))},
		{"negative seconds", `{"used_percentage":3,"resets_at":-1}`, 3, ptr(at(-1, 0))},
		{"rfc3339 string passes through", `{"used_percentage":3,"resets_at":"2026-09-06T12:00:00.000Z"}`, 3, ptr("2026-09-06T12:00:00.000Z")},
		{"out of range seconds drop only the reset", `{"used_percentage":3,"resets_at":1e300}`, 3, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := QuotaFromStatusline(decodedValue(t, `{"rate_limits":{"five_hour":`+c.raw+`}}`), nil)
			if q == nil || q.FiveHour == nil {
				t.Fatal("a reading with used_percentage is a reading")
			}
			if q.FiveHour.UsedPct != c.used {
				t.Fatal("used", q.FiveHour.UsedPct, "want", c.used)
			}
			switch {
			case c.reset == nil && q.FiveHour.ResetsAt != nil:
				t.Fatal("reset", *q.FiveHour.ResetsAt)
			case c.reset != nil && (q.FiveHour.ResetsAt == nil || *q.FiveHour.ResetsAt != *c.reset):
				t.Fatal("reset", q.FiveHour.ResetsAt, "want", *c.reset)
			}
		})
	}
}

func TestStatuslineWithoutUsedPercentageIsNoReading(t *testing.T) {
	q := QuotaFromStatusline(decodedValue(t, `{"rate_limits":{"five_hour":{"resets_at":1788650185}}}`), nil)
	if q != nil {
		t.Fatal("no used_percentage, no reading")
	}
}

func TestDecodedNumbersMatchRustAccessors(t *testing.T) {
	if f, ok := asF64(decodedValue(t, `2.5`)); !ok || f != 2.5 {
		t.Fatal("as_f64 takes any number", f, ok)
	}
	if n, ok := asI64(decodedValue(t, `3`)); !ok || n != 3 {
		t.Fatal("as_i64 takes an integer", n, ok)
	}
	for _, raw := range []string{`3.0`, `1e3`, `1.5`, `9223372036854775808`} {
		if n, ok := asI64(decodedValue(t, raw)); ok {
			t.Fatal("as_i64 is None for", raw, "got", n)
		}
	}
	if n, ok := asI64(float64(7)); !ok || n != 7 {
		t.Fatal("an encoding/json float still reads as an integer", n, ok)
	}
	if _, ok := asI64(float64(1.5)); ok {
		t.Fatal("a fractional float is not an integer")
	}
}

func TestF64ToI64SaturatesLikeRustAs(t *testing.T) {
	cases := map[float64]int64{
		1e300:         math.MaxInt64,
		-1e300:        math.MinInt64,
		math.Inf(1):   math.MaxInt64,
		math.Inf(-1):  math.MinInt64,
		math.NaN():    0,
		2.9:           2,
		-2.9:          -2,
		math.MaxInt64: math.MaxInt64,
		-9.3e18:       math.MinInt64,
	}
	for in, want := range cases {
		if got := f64ToI64(in); got != want {
			t.Fatal(in, "got", got, "want", want)
		}
	}
}

func ptr(s string) *string { return &s }
