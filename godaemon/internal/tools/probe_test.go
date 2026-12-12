package tools

import (
	"strings"
	"testing"
)

func TestParseProbeReadsPathVersionAndLogin(t *testing.T) {
	out := "AM_PATH claude /opt/homebrew/bin/claude\nAM_VER claude 2.1.0 (Claude Code)\nAM_PATH codex /usr/local/bin/codex\nAM_VER codex codex-cli 0.120.0\nAM_PATH grok \nAM_LOGIN claude ?\nAM_LOGIN codex 1\nAM_LOGIN grok 0\n"
	m := ParseProbe(out)
	if !m["claude"].Installed || !eqStr(m["claude"].Path, strp("/opt/homebrew/bin/claude")) {
		t.Fatalf("claude path: %+v", m["claude"])
	}
	if !eqStr(m["claude"].Version, strp("2.1.0 (Claude Code)")) {
		t.Fatalf("claude version: %+v", m["claude"])
	}
	if m["claude"].LoggedIn != nil {
		t.Fatalf("claude ? must be unknown, got %v", *m["claude"].LoggedIn)
	}
	if !eqBool(m["codex"].LoggedIn, boolp(true)) {
		t.Fatalf("codex logged_in: %+v", m["codex"])
	}
	if m["grok"].Installed || m["grok"].Path != nil {
		t.Fatalf("grok must not be installed: %+v", m["grok"])
	}
	if m["grok"].LoggedIn != nil {
		t.Fatalf("grok not installed + logged out must be unknown, got %v", *m["grok"].LoggedIn)
	}
}

func TestAgyProbeAsksForTokenAndParserReadsIt(t *testing.T) {
	if !strings.Contains(ProbeSh, "antigravity-cli/antigravity-oauth-token") || !strings.Contains(ProbeSh, "AM_LOGIN agy 1") || !strings.Contains(ProbeSh, "AM_LOGIN agy 0") {
		t.Fatal("probe must ask whether agy has its token")
	}
	if !strings.Contains(ProbeSh, "security find-generic-password -s gemini -a antigravity") {
		t.Fatal("macOS agy credential lives in Keychain")
	}
	m := ParseProbe("AM_PATH agy /h/.local/bin/agy\nAM_VER agy 1.2.16\nAM_LOGIN agy 0\n")
	if !eqBool(m["agy"].LoggedIn, boolp(false)) {
		t.Fatalf("agy logged out: %+v", m["agy"])
	}
	m = ParseProbe("AM_PATH agy /h/.local/bin/agy\nAM_LOGIN agy 1\n")
	if !eqBool(m["agy"].LoggedIn, boolp(true)) {
		t.Fatalf("agy logged in: %+v", m["agy"])
	}
	if ParseProbe("AM_PATH agy \nAM_LOGIN agy 0\n")["agy"].LoggedIn != nil {
		t.Fatal("not installed and no token must be unknown, not logged out")
	}
}

func TestProbeIncludesMuseAndDisablesAutoUpdateForVersionChecks(t *testing.T) {
	for _, want := range []string{
		"for k in claude codex grok agy muse; do",
		`MUSE_NO_AUTO_UPDATE=1 "$p" --version 2>/dev/null </dev/null`,
	} {
		if !strings.Contains(ProbeSh, want) {
			t.Errorf("probe is missing %q", want)
		}
	}
}

func TestParseProbeIncludesMuseAmongTheFiveCLIKinds(t *testing.T) {
	const path = "/fake/bin/muse"
	const version = "Muse Code 1.4.28"
	got := ParseProbe("AM_PATH muse " + path + "\nAM_VER muse " + version + "\nAM_LOGIN muse 1\n")
	if len(got) != 5 {
		t.Fatalf("got %d CLI kinds, want 5", len(got))
	}
	muse := got["muse"]
	if !muse.Installed || !eqStr(muse.Path, strp(path)) || !eqStr(muse.Version, strp(version)) || !eqBool(muse.LoggedIn, boolp(true)) {
		t.Fatalf("Muse probe = %+v", muse)
	}
}

func TestParseUTCOffset(t *testing.T) {
	cases := []struct {
		in   string
		want *int
	}{
		{"AM_PATH claude \nAM_TZ +0800\n", intp(8 * 3600)},
		{"AM_TZ -0330\n", intp(-(3*3600 + 1800))},
		{"AM_TZ \n", nil},
		{"AM_TZ CST\n", nil},
		{"AM_PATH claude \n", nil},
		{"AM_TZ +2500\n", nil},
	}
	for _, c := range cases {
		got := ParseUTCOffset(c.in)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Fatalf("ParseUTCOffset(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func intp(v int) *int { return &v }

func TestParseHerdrCLI(t *testing.T) {
	if got := ParseHerdrCLI("AM_TZ +0800\nAM_HERDR herdr 0.9.1\n"); !eqStr(got, strp("herdr 0.9.1")) {
		t.Fatalf("herdr version: %v", got)
	}
	if ParseHerdrCLI("AM_HERDR \n") != nil {
		t.Fatal("empty herdr line must be None")
	}
	if ParseHerdrCLI("AM_TZ +0800\n") != nil {
		t.Fatal("missing herdr line must be None")
	}
	if !strings.Contains(ProbeSh, "AM_HERDR") {
		t.Fatal("probe must ask herdr --version")
	}
}

func TestLoginAbsShRejectsUnsafeNames(t *testing.T) {
	if !strings.Contains(LoginAbsSh("claude"), `command -v claude"`) {
		t.Fatal("safe name must be used")
	}
	if strings.Contains(LoginAbsSh("cl;aude"), "cl;aude") {
		t.Fatalf("unsafe name must be blanked: %s", LoginAbsSh("cl;aude"))
	}
}
