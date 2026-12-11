package tomltext

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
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
	reordered := map[string]string{
		"aot_reorder":        "[[hosts]]\nid = \"b\"\n[[hosts]]\nid = \"a\"\n",
		"nested_bot_reorder": "[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b2\"\nname = \"y\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n",
		"project_reorder":    "# second\n[[projects]]\nid = \"p2\"\n# head\n[[projects]]\nid = \"p1\"\n\n[[projects.bots]]\nid = \"b1\"\nname = \"x\"\n",
	}
	for _, c := range fixture.Merge {
		unknown := unindexed(c.Unknown)
		owned := func(path string) bool { return !slices.Contains(unknown, path) }
		got, err := Merge(c.Old, c.Next, owned)
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if want, ok := reordered[c.Name]; ok {
			if got != want {
				t.Errorf("%s:\n got %q\nwant %q", c.Name, got, want)
			}
			continue
		}
		if got != c.Expected {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, got, c.Expected)
		}
	}
}

func unindexed(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		var keep []string
		for _, part := range strings.Split(p, ".") {
			if _, err := strconv.Atoi(part); err != nil {
				keep = append(keep, part)
			}
		}
		out = append(out, strings.Join(keep, "."))
	}
	return out
}

func TestArrayOfTablesBecomingATableIsUnsupported(t *testing.T) {
	old := "[[p]]\nid = \"1\"\n\n[t]\nk = 1\n"
	for _, next := range []string{"[p]\nm = 1\n\n[t]\nk = 1\n", "[t]\nk = 1\n\n[p.x]\nk = 1\n", "[p]\nm = 1\n\n[p.x]\nk = 1\n"} {
		if got, err := Merge(old, next, func(string) bool { return true }); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%q: got %q, %v", next, got, err)
		}
	}
}

func TestNewTableAfterReorderedArrayLandsAfterTheRewrittenRun(t *testing.T) {
	old := "[[p]]\nid = \"1\"\n\n[[p]]\nid = \"2\"\n"
	next := "[[p]]\nid = \"2\"\n\n[[p]]\nid = \"1\"\n\n[judge]\nn = 1\n"
	got, err := Merge(old, next, func(string) bool { return true })
	want := "[[p]]\nid = \"2\"\n[[p]]\nid = \"1\"\n\n[judge]\nn = 1\n"
	if err != nil || got != want {
		t.Fatalf("%v\n got %q\nwant %q", err, got, want)
	}
}

func TestOmittedTableWithUnownedKeysKeepsThemAndDropsTheOwnedOnes(t *testing.T) {
	old := "# head\n[codex]\nSTOP_HOOK = true # keep\nhooks = false\n\n[s]\nx = 1\n"
	owned := func(path string) bool { return path != "codex.STOP_HOOK" }
	got, err := Merge(old, "[s]\nx = 2\n", owned)
	if want := "# head\n[codex]\nSTOP_HOOK = true # keep\n\n[s]\nx = 2\n"; err != nil || got != want {
		t.Fatalf("%v\n got %q\nwant %q", err, got, want)
	}
	got, err = Merge("[codex]\nhooks = false\n\n[s]\nx = 1\n", "[s]\nx = 2\n", owned)
	if want := "\n[s]\nx = 2\n"; err != nil || got != want {
		t.Fatalf("%v\n got %q\nwant %q", err, got, want)
	}
}
