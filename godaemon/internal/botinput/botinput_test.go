package botinput

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func isBad(t *testing.T, e *ports.LcError, what string) {
	t.Helper()
	if e == nil || e.Kind != ports.LcBad {
		t.Errorf("%q: want 400, got %v", what, e)
	}
}

func TestAModelThatWouldBeReadAsAFlagOrSplitIntoSeveralArgsIsRefused(t *testing.T) {
	for _, m := range []string{"--dangerously-skip-permissions", "-c", "opus --foo", "opus\nbar", "opus\x1b[0m", "a\u202eb", strings.Repeat("x", 129)} {
		isBad(t, CheckModel(m), m)
	}
	for _, m := range []string{"opus", "claude-opus-5-5", "gpt-6.1-sol", "opus[1m]", "", "  sonnet  ", "openai/gpt-6:high"} {
		if e := CheckModel(m); e != nil {
			t.Errorf("%q: %v", m, e)
		}
	}
}

func TestNewDirNameIsASinglePlainPathSegment(t *testing.T) {
	for _, n := range []string{"", "  ", ".", "..", "a/b", "../x", "/", "a\nb", "a\x00b", "\u202ertl", strings.Repeat("x", 256)} {
		_, e := CheckNewDirName(n)
		isBad(t, e, n)
	}
	for n, want := range map[string]string{"proj": "proj", "  proj  ": "proj", "新 專案": "新 專案", ".hidden": ".hidden", "-dash": "-dash", "a..b": "a..b"} {
		got, e := CheckNewDirName(n)
		if e != nil || got != want {
			t.Errorf("%q: got %q %v", n, got, e)
		}
	}
	if _, e := CheckNewDirName(strings.Repeat("x", 255)); e != nil {
		t.Error(e)
	}
}

func TestEnvMayNotSetDaemonOwnedOrMalformedVariables(t *testing.T) {
	for _, kv := range [][2]string{{"AM_BOT_TOKEN", "x"}, {"AM_PORT", "1"}, {"AM_RUN_ID", "x"}, {"AM_DAEMON_EXE", "/bin/sh"}, {"A-B", "x"}, {"1A", "x"}, {"", "x"}, {"A=B", "x"}, {"OK", "a\nb"}, {"OK", "a\x00b"}} {
		isBad(t, CheckEnv(map[string]string{kv[0]: kv[1]}), kv[0]+"="+kv[1])
	}
	for _, kv := range [][2]string{{"CLAUDE_CONFIG_DIR", "$HOME/.claude-x"}, {"CODEX_HOME", "/tmp/x"}, {"HTTPS_PROXY", "http://p:1"}, {"PATH", "/usr/bin"}, {"amx", "1"}} {
		if e := CheckEnv(map[string]string{kv[0]: kv[1]}); e != nil {
			t.Errorf("%s: %v", kv[0], e)
		}
	}
	many := map[string]string{}
	for i := 0; i <= MaxEnvEntries; i++ {
		many[fmt.Sprintf("K%d", i)] = "v"
	}
	isBad(t, CheckEnv(many), "too many")
}

func TestEnvErrorsNameTheFirstKeyInSortedOrder(t *testing.T) {
	e := CheckEnv(map[string]string{"Z_BAD": "a\nb", "AM_X": "1"})
	if e == nil || e.Message != "env key `AM_X` is reserved (AM_* is set by the daemon)" {
		t.Fatalf("Rust walks a BTreeMap; got %v", e)
	}
}

func TestLabelsAndPathsAreShapedBeforeTheyReachHerdrOrTheFilesystem(t *testing.T) {
	isBad(t, CheckProjectLabel("a\nb"), "newline")
	isBad(t, CheckProjectLabel("a\x1b[31mred"), "escape")
	isBad(t, CheckProjectLabel("evil\u202etxt"), "rtl")
	isBad(t, CheckProjectLabel(strings.Repeat("長", 65)), "long")
	if e := CheckProjectLabel("agents-manager 專案"); e != nil {
		t.Error(e)
	}
	for _, p := range []string{"", "  ", ".", "..", "foo/bar", "./x", "a\x00b"} {
		isBad(t, CheckProjectPath(p), p)
	}
	for _, p := range []string{"/tmp", "~", "~/project/x"} {
		if e := CheckProjectPath(p); e != nil {
			t.Errorf("%q: %v", p, e)
		}
	}
	isBad(t, CheckArgs([]string{"a\x00"}), "nul arg")
	if e := CheckArgs([]string{"--append-system-prompt", "line1\nline2"}); e != nil {
		t.Error(e)
	}
}

func TestRemoteProjectPathsUsePosixRulesOnEveryOS(t *testing.T) {
	for _, p := range []string{"", "  ", ".", "..", "foo/bar", "./x", "a\x00b", `C:\fake\project`} {
		isBad(t, CheckRemoteProjectPath(p), p)
	}
	for _, p := range []string{"/tmp", "/fake/project", "~", "~/project/x"} {
		if e := CheckRemoteProjectPath(p); e != nil {
			t.Errorf("%q: %v", p, e)
		}
	}
}

func TestCheckIsDirRefusesFilesAndMissingPaths(t *testing.T) {
	dir := t.TempDir()
	if e := CheckIsDir(dir); e != nil {
		t.Fatal(e)
	}
	isBad(t, CheckIsDir(dir+"/missing"), "missing")
	if e := CheckIsDir(dir + "/missing"); e.Message != "project path is not a directory: "+dir+"/missing" {
		t.Fatal(e.Message)
	}
}
