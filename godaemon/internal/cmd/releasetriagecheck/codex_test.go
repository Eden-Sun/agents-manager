package releasetriagecheck

import (
	"crypto/sha1"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

const codexJSONInline = `[
 {"tag_name":"rust-v0.155.1","draft":false,"prerelease":false,"body":"## Bug Fixes\n\n- reasoning summaries stay off by default (#46467)\n\n## Changelog\n\nFull Changelog: https://example.invalid/compare\n\n- #46467 Restore none\n"},
 {"tag_name":"rust-v0.155.0","draft":false,"prerelease":false,"body":"## New Features\n\n- Added Touch ID verification\n\n## Bug Fixes\n\n- fixed x\n"},
 {"tag_name":"rust-v0.154.0","draft":false,"prerelease":false,"body":"## Chores\n\n- base\n"}
]`

const herdrMD = "# Changelog\n\n" +
	"## Unreleased\n\n## [0.9.1] - 2026-09-16\n\n### Added\n- machine 遠端指令轉發\n\n" +
	"## [0.9.0] - 2026-09-07\n\n### Changed\n- endpoint generation 1\n\n" +
	"## [0.8.2] - 2026-08-01\n\n- 基準版\n"

const changelogMD = "# Changelog\n\n## 2.1.5\n\n- fixed a\n- fixed b\n\n## 2.1.4\n\n- thing\n\n## Unreleased\n\nnope\n\n## 2.1.3\n\n- old\n"

func codexFixtureSections(t *testing.T) []Section {
	t.Helper()
	md, err := codexReleasesToMD(fixture(t, "codex_releases_0.155.json"))
	if err != nil {
		t.Fatal(err)
	}
	return sourceSections("codex", md)
}

func TestSha1KnownVectorsFromTheStdlib(t *testing.T) {
	for in, want := range map[string]string{
		"abc": "a9993e364706816aba3e25717850c26c9cd0d89d",
		"":    "da39a3ee5e6b4b0d3255bfef95601890afd80709",
	} {
		sum := sha1.Sum([]byte(in))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Fatalf("sha1(%q) = %s", in, got)
		}
	}
}

func TestIdsOfTheCodexFixtureMatchTheDedupeMarkers(t *testing.T) {
	all := codexFixtureSections(t)
	e0155 := entriesOf(t, "codex", all, "0.155.0")
	e01551 := entriesOf(t, "codex", all, "0.155.1")
	if got := findEntry(t, e0155, "status row and completion timestamps").ID; got != "9f7b1914a9" {
		t.Fatalf("id = %s", got)
	}
	if got := findEntry(t, e01551, "reasoning summaries disabled by default").ID; got != "abc15d424e" {
		t.Fatalf("id = %s", got)
	}
}

func TestCodexBodyIsCutAtTheChangelogHeadingAndHeadingsDoNotTruncateSections(t *testing.T) {
	all := codexFixtureSections(t)
	if got := versionList(all); !reflect.DeepEqual(got, []string{"0.155.1", "0.155.0"}) {
		t.Fatalf("versions = %v", got)
	}
	e0155 := entriesOf(t, "codex", all, "0.155.0")
	if len(e0155) != 13 {
		t.Fatalf("entries = %d, want 13（策展過的段落 6+6+1；## Changelog 以下的 PR 流水帳不產生 entry）", len(e0155))
	}
	for _, e := range e0155 {
		if strings.HasPrefix(e.Text, "#43521") || strings.Contains(e.Text, "@copyberry") {
			t.Fatalf("changelog flood leaked: %s", e.Text)
		}
	}
	status := findEntry(t, e0155, "status row and completion timestamps")
	if status.Bucket != BucketKept || !containsString(status.Categories, "tui") {
		t.Fatalf("status entry: %+v", status)
	}
	if findEntry(t, e0155, "/voice").Bucket != BucketDropped || findEntry(t, e0155, "Touch ID").Bucket != BucketDropped || findEntry(t, e0155, "Python SDK").Bucket != BucketDropped {
		t.Fatal("expected drops")
	}
	if n := len(entriesOf(t, "codex", all, "0.155.1")); n != 1 {
		t.Fatalf("0.155.1 entries = %d", n)
	}
	md, err := codexReleasesToMD(fixture(t, "codex_releases_0.155.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range parseChangelog(md) {
		if strings.Contains(s.Body, "Touch ID") {
			t.Fatal("parseChangelog must not see the codex body as one truncated section")
		}
	}
}

func TestCodexReleasesBecomeChangelogMarkdown(t *testing.T) {
	json := `[
	  {"tag_name":"rust-v0.154.0","prerelease":false,"draft":false,"body":"New Features\n\n- thing"},
	  {"tag_name":"rust-v0.154.0-alpha.6","prerelease":true,"draft":false,"body":"nope"},
	  {"tag_name":"rust-v0.153.4","prerelease":false,"draft":false,"body":"- older"}
	]`
	md, err := codexReleasesToMD(json)
	if err != nil {
		t.Fatal(err)
	}
	s := parseChangelog(md)
	if got := versionList(s); !reflect.DeepEqual(got, []string{"0.154.0", "0.153.4"}) {
		t.Fatalf("versions = %v", got)
	}
	p := pickSections(s, strPtr("0.153.4"), "0.154.0")
	if len(p) != 1 || !strings.Contains(p[0].Body, "- thing") {
		t.Fatalf("picked %+v", p)
	}
	if _, err := codexReleasesToMD("[]"); err == nil {
		t.Fatal("empty releases accepted")
	}
}

func TestCodexLookupKeepsTheReleaseBodyUnderItsOwnH2Headings(t *testing.T) {
	md, err := codexReleasesToMD(codexJSONInline)
	if err != nil {
		t.Fatal(err)
	}
	all := sourceSections("codex", md)
	if got := versionList(all); !reflect.DeepEqual(got, []string{"0.155.1", "0.155.0", "0.154.0"}) {
		t.Fatalf("versions = %v", got)
	}
	if !strings.Contains(all[0].Body, "## Bug Fixes") || !strings.Contains(all[0].Body, "reasoning summaries") {
		t.Fatalf("body = %q", all[0].Body)
	}
	if strings.Contains(all[0].Body, "Full Changelog") {
		t.Fatal("PR list after ## Changelog must not be carried")
	}
	if !strings.Contains(all[1].Body, "Touch ID") || !strings.Contains(all[1].Body, "fixed x") {
		t.Fatalf("body = %q", all[1].Body)
	}
}

func TestParsesKeepAChangelogBracketHeadings(t *testing.T) {
	s := parseChangelog(herdrMD)
	if got := versionList(s); !reflect.DeepEqual(got, []string{"0.9.1", "0.9.0", "0.8.2"}) {
		t.Fatalf("versions = %v", got)
	}
	if !strings.Contains(s[0].Body, "machine 遠端指令轉發") {
		t.Fatalf("body = %q", s[0].Body)
	}
	if p := pickSections(s, strPtr("0.8.2"), "0.9.1"); !reflect.DeepEqual(versionList(p), []string{"0.9.1", "0.9.0"}) {
		t.Fatalf("picked = %v", versionList(p))
	}
}

func TestSplitsVersionsAndSkipsNonVersionHeadings(t *testing.T) {
	s := parseChangelog(changelogMD)
	if got := versionList(s); !reflect.DeepEqual(got, []string{"2.1.5", "2.1.4", "2.1.3"}) {
		t.Fatalf("versions = %v", got)
	}
	if s[0].Body != "- fixed a\n- fixed b" {
		t.Fatalf("body = %q", s[0].Body)
	}
}

func TestPicksTheRangeNewestFirst(t *testing.T) {
	s := parseChangelog(changelogMD)
	if p := pickSections(s, strPtr("2.1.3"), "2.1.5 (Claude Code)"); !reflect.DeepEqual(versionList(p), []string{"2.1.5", "2.1.4"}) {
		t.Fatalf("range = %v", versionList(p))
	}
	if p := pickSections(s, nil, "2.1.4"); !reflect.DeepEqual(versionList(p), []string{"2.1.4"}) {
		t.Fatalf("only = %v", versionList(p))
	}
	if len(pickSections(s, strPtr("2.1.5"), "2.1.5")) != 0 {
		t.Fatal("from == to must be empty")
	}
	if len(pickSections(s, nil, "9.9.9")) != 0 {
		t.Fatal("unknown target must be empty")
	}
}

func TestVersionParsingToleratesSuffixes(t *testing.T) {
	for in, want := range map[string]string{"2.1.0 (Claude Code)": "2.1.0", "v1.0": "1.0", "[0.9.0] - 2026-09-07": "0.9.0"} {
		if got, ok := versionString(in); !ok || got != want {
			t.Fatalf("%q -> %q %v", in, got, ok)
		}
	}
	if _, ok := versionString("nope"); ok {
		t.Fatal("nope parsed")
	}
}

func TestAgyChangelogSplitsPerVersionAndToleratesTheIndentedHeading(t *testing.T) {
	all := parseChangelog(fixture(t, "agy_1.4.4-1.4.6.md"))
	if got := versionList(all); !reflect.DeepEqual(got, []string{"1.4.6", "1.4.5", "1.4.4"}) {
		t.Fatalf("versions = %v", got)
	}
	var counts []int
	for _, s := range all {
		counts = append(counts, bulletCount(s))
	}
	if !reflect.DeepEqual(counts, []int{11, 12, 18}) {
		t.Fatalf("bullets = %v", counts)
	}
	indented := fixture(t, "agy_1.1.3-1.1.5_indented_heading.md")
	if !strings.Contains(indented, "\n ## 1.1.4\n") {
		t.Fatal("fixture lost its indented heading")
	}
	all = parseChangelog(indented)
	if got := versionList(all); !reflect.DeepEqual(got, []string{"1.1.5", "1.1.4", "1.1.3"}) {
		t.Fatalf("indented versions = %v", got)
	}
	if bulletCount(all[1]) != 7 {
		t.Fatalf("1.1.4 bullets = %d", bulletCount(all[1]))
	}
	md := "## 1.0.1\n\n- a\n  ## not a version\n- b\n\n## 1.0.0\n\n- c\n"
	all = parseChangelog(md)
	if got := versionList(all); !reflect.DeepEqual(got, []string{"1.0.1", "1.0.0"}) || bulletCount(all[0]) != 2 {
		t.Fatalf("inline sections = %v", got)
	}
}

func TestGrokExternalMDSplitsTheStableWindowIntoOneSectionPerVersion(t *testing.T) {
	grokMD := fixture(t, "grok_1.0.67.external.md")
	all := grokSections(grokMD)
	if got := versionList(all); !reflect.DeepEqual(got, []string{"1.0.67", "1.0.66", "1.0.65", "1.0.64", "1.0.63"}) {
		t.Fatalf("versions = %v", got)
	}
	sum := 0
	for _, s := range all {
		sum += bulletCount(s)
	}
	if sum != 43 {
		t.Fatalf("bullets = %d, want 43（跟 .external.json 的條數一致）", sum)
	}
	for _, s := range all {
		if s.Version == "1.0.64" && bulletCount(s) != 19 {
			t.Fatalf("1.0.64 bullets = %d", bulletCount(s))
		}
	}
	if !strings.Contains(all[0].Body, "## Features") || !strings.Contains(all[0].Body, "## Bug Fixes") {
		t.Fatal("sub-headings must stay in the body")
	}
	if len(parseChangelog(grokMD)) != 0 {
		t.Fatal("a level-1 heading is not parseChangelog's format")
	}
	if len(grokSections("not a changelog\n## 1.0.0\n- x")) != 0 {
		t.Fatal("grok sections from a non-grok file")
	}
}
