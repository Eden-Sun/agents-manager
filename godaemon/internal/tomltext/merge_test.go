package tomltext

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

type mergeCase struct {
	Name     string   `json:"name"`
	Old      string   `json:"old"`
	Next     string   `json:"next"`
	Unknown  []string `json:"unknown"`
	Expected string   `json:"expected"`
}

func TestMergeMatchesRustTomlEditFixture(t *testing.T) {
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
		owned := func(path string) bool { return !slices.Contains(c.Unknown, path) }
		got, err := Merge(c.Old, c.Next, owned)
		if err != nil {
			if err == ErrUnsupported {
				if c.Name != "aot_reorder" {
					t.Errorf("%s: unexpectedly unsupported", c.Name)
				}
				continue
			}
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if got != c.Expected {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, got, c.Expected)
		}
	}
}
