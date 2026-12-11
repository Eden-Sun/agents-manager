package rstime

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

func TestMatchesTheRustFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/rust.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Group string          `json:"group"`
		In    string          `json:"in"`
		Want  json.RawMessage `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, c := range cases {
		seen[c.Group]++
		null := string(c.Want) == "null"
		switch c.Group {
		case "rfc3339", "add", "relaxed":
			var want struct {
				MS    int64  `json:"ms"`
				ISO   string `json:"iso"`
				Sec   int64  `json:"sec"`
				Nanos int    `json:"nanos"`
			}
			if err := json.Unmarshal(c.Want, &want); err != nil {
				t.Fatal(err)
			}
			in, delta, _ := strings.Cut(c.In, "|")
			parse := ParseRFC3339
			if c.Group == "relaxed" {
				parse = ParseRelaxed
			}
			got, ok := parse(in)
			if ok && c.Group == "add" {
				nanos, err := strconv.ParseInt(delta, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				got = got.Add(time.Duration(nanos))
			}
			sec, nanos := got.Split()
			if ok == null || (ok && (got.Instant.UnixMilli() != want.MS || got.ISOMillis() != want.ISO || sec != want.Sec || nanos != want.Nanos)) {
				t.Errorf("%q: %v %d.%d %s, want %s", c.In, ok, sec, nanos, got.ISOMillis(), c.Want)
			}
		case "since":
			var want int64
			if err := json.Unmarshal(c.Want, &want); err != nil {
				t.Fatal(err)
			}
			ts, now, _ := strings.Cut(c.In, "|")
			a, aok := ParseRFC3339(ts)
			b, bok := ParseRFC3339(now)
			if got := b.SecsSince(a); !aok || !bok || got != want {
				t.Errorf("%q: %d, want %d", c.In, got, want)
			}
		case "tz":
			var want int
			if err := json.Unmarshal(c.Want, &want); err != nil {
				t.Fatal(err)
			}
			zone, in, _ := strings.Cut(c.In, "|")
			loc, err := time.LoadLocation(zone)
			if err != nil {
				t.Fatal(err)
			}
			at, ok := ParseRelaxed(in)
			if _, got := InChronoTz(at.Instant, loc).Zone(); !ok || got != want {
				t.Errorf("%q: offset %d, want %d", c.In, got, want)
			}
		case "version":
			var want []uint64
			if err := json.Unmarshal(c.Want, &want); err != nil {
				t.Fatal(err)
			}
			got, ok := ParseVersion(c.In)
			if ok == null || !slices.Equal(got, want) {
				t.Errorf("%q: %v %v, want %s", c.In, got, ok, c.Want)
			}
		default:
			t.Fatal(c.Group)
		}
	}
	if seen["rfc3339"] < 45 || seen["add"] < 50 || seen["version"] < 20 || seen["relaxed"] < 55 || seen["tz"] < 40 || seen["since"] < 15 {
		t.Fatal(seen)
	}
}

func TestALeapSecondSortsBeforeTheNextSecond(t *testing.T) {
	leap, _ := ParseRFC3339("2026-12-31T23:59:60.500Z")
	next, _ := ParseRFC3339("2027-01-01T00:00:00Z")
	before, _ := ParseRFC3339("2026-12-31T23:59:59.999Z")
	if leap.Compare(next) != -1 || leap.Compare(before) != 1 || next.Compare(leap) != 1 || leap.Compare(leap) != 0 {
		t.Fatal(leap.Compare(next), leap.Compare(before))
	}
}
