package releasetriagecheck

import (
	"reflect"
	"strings"
	"testing"
)

func TestCliVersionOutputWithANamePrefixIsStillAVersion(t *testing.T) {
	for _, c := range []struct {
		line string
		want string
		ok   bool
	}{
		{"codex-cli 0.154.0", "0.154.0", true},
		{"2.1.278 (Claude Code)", "2.1.278", true},
		{"herdr 0.8.2", "0.8.2", true},
		{"claude.real 2.1.278", "2.1.278", true},
		{"herdr.exe 0.9.1 (build 2026.09.10)", "0.9.1", true},
		{"codex-cli", "", false},
		{"", "", false},
	} {
		got, ok := cliVersionString(c.line)
		if got != c.want || ok != c.ok {
			t.Fatalf("%q: got (%q, %v), want (%q, %v)", c.line, got, ok, c.want, c.ok)
		}
	}
}

func TestVersionCompareIsNumeric(t *testing.T) {
	if cmpVer(parseVer("0.10.0"), parseVer("0.9.1")) <= 0 {
		t.Fatal("0.10.0 must sort after 0.9.1")
	}
	if cmpVer(parseVer("garbage"), parseVer("0.0.1")) >= 0 {
		t.Fatal("unparseable must sort before any version")
	}
}

func TestEntrySplittingJoinsContinuationsAndStopsAtBlankOrHeading(t *testing.T) {
	body := "intro line\n- first\n  wraps here\n  - nested\n\n  orphan after blank\n- second\n## New Features\n- third   spaced"
	want := []string{"first wraps here - nested", "second", "third spaced"}
	if got := splitEntryTexts(body); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestIdsAreStableAndMatchTheDedupeMarkersAlreadyInUse(t *testing.T) {
	e277 := entriesOf(t, "claude", claudeSections(t), "2.1.277")
	if got := findEntry(t, e277, "invisible Unicode formatting").ID; got != "b61f2b664d" {
		t.Fatalf("id = %s", got)
	}
	if got := findEntry(t, e277, "Added AGENTS.md support").ID; got != "4257013a6a" {
		t.Fatalf("id = %s", got)
	}
	if got := findEntry(t, e277, "terminal color codes").ID; got != "c9928fd626" {
		t.Fatalf("id = %s", got)
	}
	if entryID("claude", "2.1.277", "  a   b\n c ") != entryID("claude", "2.1.277", "a b c") {
		t.Fatal("whitespace must normalize before hashing")
	}
	if entryID("claude", "2.1.277", "a") == entryID("codex", "2.1.277", "a") {
		t.Fatal("kind must be part of the id")
	}
}

func TestClaudeFixtureSplitsIntoNinetyEntriesAndDroppedOnesNameTheirRule(t *testing.T) {
	all := claudeSections(t)
	var versions []string
	for _, s := range all {
		versions = append(versions, s.Version)
	}
	if !reflect.DeepEqual(versions, []string{"2.1.278", "2.1.277", "2.1.276"}) {
		t.Fatalf("versions = %v", versions)
	}
	total := 0
	for _, s := range all {
		es, err := buildEntries("claude", s)
		if err != nil {
			t.Fatal(err)
		}
		total += len(es)
		for _, e := range es {
			surface := strings.HasPrefix(e.Text, "[VSCode]") || strings.HasPrefix(e.Text, "[Claude Tag]") || strings.HasPrefix(e.Text, "[Claude Code on the web]")
			if (surface || strings.Contains(strings.ToLower(e.Text), "gateway")) && e.Bucket != BucketDropped {
				t.Fatalf("surface/gateway entry kept: %s", e.Text)
			}
			if e.Bucket == BucketDropped && len(e.Rules) == 0 {
				t.Fatalf("dropped entry without rule name: %s", e.Text)
			}
			if e.Bucket == BucketKept && len(e.Categories) == 0 {
				t.Fatalf("kept entry without category: %s", e.Text)
			}
		}
	}
	if total != 90 {
		t.Fatalf("total entries = %d, want 90", total)
	}
}

func TestClaudeFixtureKeepsTheEntriesThatMatter(t *testing.T) {
	e277 := entriesOf(t, "claude", claudeSections(t), "2.1.277")
	unicode := findEntry(t, e277, "invisible Unicode formatting")
	if unicode.Bucket != BucketKept || !containsString(unicode.Categories, "tui") {
		t.Fatalf("unicode entry: %+v", unicode)
	}
	agents := findEntry(t, e277, "Added AGENTS.md support")
	if agents.Bucket != BucketKept || !containsString(agents.Categories, "instructions") || containsString(agents.Rules, "cloud-provider") {
		t.Fatalf("agents entry: %+v", agents)
	}
	if color := findEntry(t, e277, "terminal color codes"); color.Bucket != BucketKept {
		t.Fatalf("color entry: %+v", color)
	}
}

func TestVersion21276WithOnlyAGatewayEntryIsEmpty(t *testing.T) {
	e276 := entriesOf(t, "claude", claudeSections(t), "2.1.276")
	if len(e276) != 1 || e276[0].Bucket != BucketDropped || !reflect.DeepEqual(e276[0].Rules, []string{"gateway"}) {
		t.Fatalf("2.1.276 entries: %+v", e276)
	}
}

func TestSectionsKeepSubHeadingsAndTakeOnlyVersionHeadings(t *testing.T) {
	md := "## 0.2.0\n## Features\n- Added `--fast` mode\n## Changelog\n- PR list\n## 0.1.0\n- Initial\n"
	got := codexSections(md)
	if len(got) != 2 || got[0].Version != "0.2.0" || got[1].Version != "0.1.0" {
		t.Fatalf("sections = %+v", got)
	}
	if !strings.Contains(got[0].Body, "## Features") || strings.Contains(got[0].Body, "PR list") {
		t.Fatalf("codex body cut wrong: %q", got[0].Body)
	}
}

func TestPickSectionsBoundsFromAndToAndSortsNewestFirst(t *testing.T) {
	all := []Section{{"0.9.0", "- a"}, {"0.10.0", "- b"}, {"0.9.1", "- c"}, {"0.11.0", "- d"}}
	from := "0.9.0"
	got := pickSections(all, &from, "0.10.0")
	var versions []string
	for _, s := range got {
		versions = append(versions, s.Version)
	}
	if !reflect.DeepEqual(versions, []string{"0.10.0", "0.9.1"}) {
		t.Fatalf("picked = %v", versions)
	}
	if len(pickSections(all, nil, "0.9.1")) != 1 {
		t.Fatal("from=nil must select only the target")
	}
	if len(pickSections(all, nil, "0.12.0")) != 0 {
		t.Fatal("missing target must select nothing")
	}
}

func TestLatestVersionIsNumericMaximum(t *testing.T) {
	v, ok := latestVersion([]Section{{"0.9.0", ""}, {"0.10.0", ""}, {"bad", ""}})
	if !ok || v != "0.10.0" {
		t.Fatalf("latest = %q %v", v, ok)
	}
}

func TestRustLinesMatchesStrLinesSemantics(t *testing.T) {
	cases := map[string][]string{
		"":           nil,
		"a":          {"a"},
		"a\n":        {"a"},
		"a\n\n":      {"a", ""},
		"a\r\nb\r\n": {"a", "b"},
		"a\r":        {"a\r"},
	}
	for in, want := range cases {
		if got := rustLines(in); !reflect.DeepEqual(got, want) {
			t.Fatalf("rustLines(%q) = %q, want %q", in, got, want)
		}
	}
}
