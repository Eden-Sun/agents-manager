package tomltext

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestMergeTreeMatchesRustTomlEditFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/toml_edit_fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Merge []mergeCase `json:"merge"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil || len(fixture.Merge) == 0 {
		t.Fatalf("fixture: %v", err)
	}
	for _, c := range fixture.Merge {
		unknown := unindexed(c.Unknown)
		owned := func(path []string) bool { return !slices.Contains(unknown, joinKey(path)) }
		got, err := MergeTree(c.Old, c.Next, owned, nil)
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if got != c.Expected {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, got, c.Expected)
		}
	}
}
