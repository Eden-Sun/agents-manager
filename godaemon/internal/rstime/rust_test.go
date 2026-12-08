package rstime

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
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
		case "rfc3339":
			var want struct {
				MS  int64  `json:"ms"`
				ISO string `json:"iso"`
			}
			if err := json.Unmarshal(c.Want, &want); err != nil {
				t.Fatal(err)
			}
			got, ok := ParseRFC3339(c.In)
			if ok == null || (ok && (got.Instant.UnixMilli() != want.MS || got.ISOMillis() != want.ISO)) {
				t.Errorf("%q: %v %v %s, want %s", c.In, ok, got.Instant.UnixMilli(), got.ISOMillis(), c.Want)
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
	if seen["rfc3339"] < 30 || seen["version"] < 20 {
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
