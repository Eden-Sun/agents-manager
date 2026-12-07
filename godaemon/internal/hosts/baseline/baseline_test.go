package baseline

import (
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sp(s string) *string {
	return &s
}

func testManifest() *Manifest {
	return &Manifest{
		Tools:          []Item{{Name: "rtk", Severity: Warn, Note: sp("省 token")}, {Name: "herdr", Severity: Critical}, {Name: "jq", Severity: Warn}},
		ClaudeFiles:    []Item{{Name: "settings.json", Severity: Critical}, {Name: "RTK.md", Severity: Warn, OnlyIfTool: sp("rtk")}},
		ClaudeKeys:     []ClaudeKey{{Name: "statusLine", Key: "statusLine", Severity: Warn, Note: sp("狀態列")}},
		MacOnlyPlugins: []string{"computer-use"},
		CodexFiles:     []Item{{Name: "config.toml", Severity: Critical}},
		CodexKeys:      []CodexKey{{Key: "features.hooks", Check: CodexTrue, Severity: Warn}},
		HerdrFiles:     []Item{{Name: "config.toml", Severity: Warn}},
		AgyRTK:         Warn,
	}
}

const probeEnd = "AM_BL end\n"

func ids(issues []Issue) []string {
	out := []string{}
	for _, i := range issues {
		out = append(out, i.ID)
	}
	return out
}

func TestWithoutEndMarkerTheResultIsUnknown(t *testing.T) {
	if _, ok := Evaluate("AM_BL begin\nAM_BL tool rtk\n", testManifest()); ok {
		t.Fatal("a cut-short probe is unknown, not an empty list")
	}
}

func TestMatchingHostHasNoIssues(t *testing.T) {
	out := "AM_BL begin\nAM_BL os Linux\nAM_BL tool rtk /usr/bin/rtk\nAM_BL tool herdr /usr/bin/herdr\nAM_BL tool jq /usr/bin/jq\n" +
		"AM_BL claude-file default settings.json 1\nAM_BL claude-file default RTK.md 1\nAM_BL claude-key default statusLine 1\n" +
		"AM_BL codex-file config.toml 1\nAM_BL codex-key features.hooks 1\nAM_BL herdr-file config.toml 1\nAM_BL agy-rtk 1\nAM_BL gitconfig-token 0\n" + probeEnd
	issues, ok := Evaluate(out, testManifest())
	if !ok || len(issues) != 0 {
		t.Fatalf("got %v %v", issues, ok)
	}
}

func TestMissingItemsAreNamedWithSeverityAndNote(t *testing.T) {
	out := "AM_BL os Linux\nAM_BL tool rtk /usr/bin/rtk\nAM_BL tool herdr \nAM_BL tool jq /usr/bin/jq\n" +
		"AM_BL claude-file default settings.json 1\nAM_BL claude-file default RTK.md 0\nAM_BL claude-key default statusLine 0\n" +
		"AM_BL codex-file config.toml 1\nAM_BL codex-key features.hooks 0\nAM_BL herdr-file config.toml 0\nAM_BL agy-rtk 0\n" + probeEnd
	issues, ok := Evaluate(out, testManifest())
	if !ok {
		t.Fatal("probe finished")
	}
	want := []string{"tool.herdr", "claude.default.RTK.md", "claude.default.settings.json:statusLine", "codex.config.toml:features.hooks", "herdr.config.toml", "agy.rtk_rewrite"}
	if !reflect.DeepEqual(ids(issues), want) {
		t.Fatalf("ids %v", ids(issues))
	}
	for _, i := range issues {
		if i.ID == "tool.herdr" && i.Severity != Critical {
			t.Fatal("herdr must be critical")
		}
		if i.ID == "claude.default.settings.json:statusLine" && (i.Note == nil || *i.Note != "狀態列") {
			t.Fatal("the key's note must travel with the issue")
		}
	}
}

func TestOptionalItemsCarryPurposeNoteAndSkipWhenToolAbsent(t *testing.T) {
	out := "AM_BL os Linux\nAM_BL tool rtk \nAM_BL tool herdr /x\nAM_BL claude-file default settings.json 1\nAM_BL claude-file default RTK.md 0\n" + probeEnd
	issues, _ := Evaluate(out, testManifest())
	for _, i := range issues {
		if i.ID == "claude.default.RTK.md" {
			t.Fatal("RTK.md is only checked when rtk is installed")
		}
	}
	out = "AM_BL os Linux\nAM_BL tool rtk \nAM_BL tool herdr /x\nAM_BL claude-file default settings.json 1\n" + probeEnd
	issues, _ = Evaluate(out, testManifest())
	if len(issues) != 1 || issues[0].ID != "tool.rtk" || issues[0].Note == nil || *issues[0].Note != "省 token" {
		t.Fatalf("got %+v", issues)
	}
}

func TestMissingSettingsFileDoesNotAlsoListItsKeys(t *testing.T) {
	out := "AM_BL claude-file default settings.json 0\nAM_BL claude-key default statusLine 0\nAM_BL codex-file config.toml 0\nAM_BL codex-key features.hooks 0\n" + probeEnd
	issues, _ := Evaluate(out, testManifest())
	want := []string{"claude.default.settings.json", "codex.config.toml"}
	if !reflect.DeepEqual(ids(issues), want) {
		t.Fatalf("ids %v", ids(issues))
	}
}

func TestSettingsJSONThatCannotBeReadIsOneCriticalIssue(t *testing.T) {
	out := "AM_BL claude-file default settings.json 1\nAM_BL claude-key default statusLine x\n" + probeEnd
	issues, _ := Evaluate(out, testManifest())
	if len(issues) != 1 || issues[0].ID != "claude.default.settings.json:json" || issues[0].Severity != Critical {
		t.Fatalf("got %+v", issues)
	}
}

func TestUnknownKeyStateIsNotMissing(t *testing.T) {
	out := "AM_BL claude-file default settings.json 1\nAM_BL claude-key default statusLine ?\n" + probeEnd
	issues, _ := Evaluate(out, testManifest())
	if len(issues) != 0 {
		t.Fatalf("jq missing means unknown, not missing: %+v", issues)
	}
}

func TestMacOnlyPluginOnlyOnDarwin(t *testing.T) {
	linux := "AM_BL os Linux\nAM_BL claude-file default settings.json 1\nAM_BL claude-plugin default computer-use 0\n" + probeEnd
	if issues, _ := Evaluate(linux, testManifest()); len(issues) != 0 {
		t.Fatalf("linux: %+v", issues)
	}
	mac := "AM_BL os Darwin\nAM_BL claude-file default settings.json 1\nAM_BL claude-plugin default computer-use 0\n" + probeEnd
	issues, _ := Evaluate(mac, testManifest())
	if len(issues) != 1 || issues[0].ID != "claude.default.plugin:computer-use" || issues[0].Severity != Warn {
		t.Fatalf("darwin: %+v", issues)
	}
}

func TestGitconfigTokenIsWarnedWithoutEchoingIt(t *testing.T) {
	out := "AM_BL os Linux\nAM_BL gitconfig-token 1\n" + probeEnd
	issues, _ := Evaluate(out, testManifest())
	if len(issues) != 1 || issues[0].ID != "gitconfig.token" || strings.Contains(issues[0].Message, "ghp_") {
		t.Fatalf("got %+v", issues)
	}
}

func TestDuplicateIssuesAreListedOnce(t *testing.T) {
	out := "AM_BL tool rtk \nAM_BL tool rtk \n" + probeEnd
	issues, _ := Evaluate(out, testManifest())
	if len(issues) != 1 {
		t.Fatalf("got %d", len(issues))
	}
}

func TestOSOf(t *testing.T) {
	if v, ok := OSOf("AM_BL os Darwin  \nAM_BL end\n"); !ok || v != "Darwin" {
		t.Fatalf("got %q %v", v, ok)
	}
	if _, ok := OSOf("AM_BL os \n"); ok {
		t.Fatal("empty os is absent")
	}
}

func TestRenderedProbeRunsReadOnlyAgainstAFakeHome(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(home+"/.claude", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home+"/.claude/settings.json", []byte(`{"statusLine":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	script := RenderBaselineSh(testManifest())
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{"HOME=" + home, "SHELL=/bin/sh", "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("probe failed: %v\n%s", err, out)
	}
	text := string(out)
	if !strings.Contains(text, "AM_BL end") || !strings.Contains(text, "AM_BL claude-dir default") {
		t.Fatalf("probe output:\n%s", text)
	}
	if !strings.Contains(text, "AM_BL claude-key default statusLine 1") {
		t.Fatalf("settings key not read:\n%s", text)
	}
	if _, err := os.Stat(home + "/.claude/settings.json.bak"); err == nil {
		t.Fatal("probe must not write")
	}
}

func TestRenderSubstitutesEveryPlaceholder(t *testing.T) {
	s := RenderBaselineSh(testManifest())
	for _, p := range []string{"__AM_", "__AM_AGY_RTK__"} {
		if strings.Contains(s, p) {
			t.Fatalf("placeholder left behind: %s", p)
		}
	}
	if !strings.Contains(s, "'rtk' 'herdr' 'jq'") {
		t.Fatal("tools must be single-quoted words")
	}
}

func TestSnapshotMarksStaleAndFailed(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	fresh := Report{CheckedAt: now.Add(-time.Hour).Format(time.RFC3339)}
	if fresh.Snapshot(now).Stale {
		t.Fatal("recent result is not stale")
	}
	old := Report{CheckedAt: now.Add(-8 * time.Hour).Format(time.RFC3339)}
	if !old.Snapshot(now).Stale {
		t.Fatal("older than recheck plus grace is stale")
	}
	failed := Report{CheckedAt: now.Format(time.RFC3339), FailedAt: sp(now.Format(time.RFC3339))}
	if !failed.Snapshot(now).Stale {
		t.Fatal("a failed detection is stale")
	}
	if !(Report{CheckedAt: "not a time"}).Snapshot(now).Stale {
		t.Fatal("unreadable time is stale")
	}
}

func TestAlertKeyIsOrderIndependentAndOnlyForIssues(t *testing.T) {
	a := Report{IssuesKnown: true, CheckedAt: "t", Issues: []Issue{{ID: "b", Severity: Critical, Message: "m"}, {ID: "a", Severity: Warn, Message: "n"}}}
	b := Report{IssuesKnown: true, CheckedAt: "t", Issues: []Issue{{ID: "a", Severity: Warn, Message: "n"}, {ID: "b", Severity: Critical, Message: "m"}}}
	ka, pa, ok := AlertFor("mac", a)
	kb, _, _ := AlertFor("mac", b)
	if !ok || ka != kb {
		t.Fatalf("keys %q %q", ka, kb)
	}
	if !strings.HasPrefix(ka, "ops_alert:daemon:host_baseline:mac:") || len(ka) != len("ops_alert:daemon:host_baseline:mac:")+12 {
		t.Fatalf("key shape %q", ka)
	}
	if pa["critical"] != 1 || pa["reason"] != "host_baseline" || pa["subject"] != "mac" {
		t.Fatalf("payload %+v", pa)
	}
	if _, _, ok := AlertFor("mac", Report{IssuesKnown: true}); ok {
		t.Fatal("no issues, no alert")
	}
	if _, _, ok := AlertFor("mac", Report{}); ok {
		t.Fatal("unknown result, no alert")
	}
}
