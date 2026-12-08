package cacheclock

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestCompactedSinceMatchesTheRustFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/rust.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		In   string `json:"in"`
		Want bool   `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 30 {
		t.Fatal(len(cases))
	}
	for _, c := range cases {
		at, compacted, _ := strings.Cut(c.In, "|")
		if got := CompactedSince(&at, &LastTurn{CompactedAt: &compacted}); got != c.Want {
			t.Errorf("%q: %v, want %v", c.In, got, c.Want)
		}
	}
}
