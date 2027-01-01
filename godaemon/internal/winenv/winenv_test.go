package winenv

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindInPathOrderAndStartableOnly(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	mustMkdir(t, filepath.Join(first, "codex.exe"))
	mustMkdir(t, second)
	for _, f := range []string{"claude", "claude.ps1", "grok.cmd"} {
		mustWrite(t, filepath.Join(first, f))
	}
	for _, f := range []string{"claude.cmd", "claude.exe", "grok.exe", "codex.exe"} {
		mustWrite(t, filepath.Join(second, f))
	}
	pathValue := joinList([]string{"relative", first, second})
	if got, want := findIn(pathValue, "", "claude"), filepath.Join(second, "claude.exe"); got != want {
		t.Errorf("claude = %q, want %q", got, want)
	}
	if got, want := findIn(pathValue, "", "grok"), filepath.Join(first, "grok.cmd"); got != want {
		t.Errorf("grok = %q, want %q", got, want)
	}
	if got, want := findIn(pathValue, "", "codex"), filepath.Join(second, "codex.exe"); got != want {
		t.Errorf("codex = %q, want %q", got, want)
	}
	if got := findIn(pathValue, "", "agy"); got != "" {
		t.Errorf("agy = %q, want empty", got)
	}
	if got, want := findIn(pathValue, ".EXE;.CMD;.BAT;.PS1", "claude"), filepath.Join(second, "claude.exe"); got != want {
		t.Errorf("claude with PATHEXT = %q, want %q", got, want)
	}
	if got := findIn(pathValue, ".PS1", "claude"); got != "" {
		t.Errorf("claude PS1-only PATHEXT = %q, want empty", got)
	}
}

func TestExtendedPathAppendsOnce(t *testing.T) {
	root := "/apps"
	if runtime.GOOS == "windows" {
		root = `C:\apps`
	}
	dir := func(name string) string { return filepath.Join(root, name) }
	current := joinList([]string{dir("Windows"), dir("Tools")})
	added := []string{
		joinList([]string{dir("windows"), dir("System")}),
		joinList([]string{"relative", dir("Links"), dir("system") + string(filepath.Separator)}),
	}
	extended, ok := extendedPath(current, added)
	if !ok {
		t.Fatal("extendedPath not ok")
	}
	want := joinList([]string{dir("Windows"), dir("Tools"), dir("System"), dir("Links")})
	if extended != want {
		t.Errorf("extended = %q, want %q", extended, want)
	}
	if _, ok := extendedPath(extended, added); ok {
		t.Error("second extendedPath reported a change")
	}
}

func TestHerdrIsOld(t *testing.T) {
	cases := []struct {
		version string
		old     bool
		known   bool
	}{
		{"herdr 0.9.4", true, true},
		{"herdr 0.9.5", false, true},
		{"herdr 0.10.0", false, true},
		{"", false, false},
		{"herdr", false, false},
	}
	for _, c := range cases {
		old, known := HerdrIsOld(c.version)
		if old != c.old || known != c.known {
			t.Errorf("HerdrIsOld(%q) = (%v, %v), want (%v, %v)", c.version, old, known, c.old, c.known)
		}
	}
}

func prog(name, version string) Program {
	p := Program{Name: name}
	if version != "" {
		p.Path = name + ".exe"
		p.Version = version
	}
	return p
}

func TestReportWarnsAboutAnOldClaude(t *testing.T) {
	for version, old := range map[string]bool{"2.1.138 (Claude Code)": true, "2.1.294 (Claude Code)": true, "2.1.295 (Claude Code)": false, "3.0.0": false, "": true, "dev build": true} {
		p := prog("claude", version)
		p.Path = "claude.exe"
		if got := Report([]Program{p}, ""); strings.Contains(got, "[警告] claude") != old {
			t.Errorf("%s: %s", version, got)
		}
	}
}

func TestReport(t *testing.T) {
	text := Report([]Program{prog("herdr", ""), prog("claude", "2.1.334 (Claude Code)"), prog("codex", "")}, "")
	for _, want := range []string{
		"[缺少] herdr：主要功能",
		"winget install --id Herdr.Herdr -e",
		"[正常] claude 2.1.334",
		"[警告] 找不到 codex：codex 的 bot 不能啟動",
		"winget install --id OpenAI.Codex -e",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report missing %q:\n%s", want, text)
		}
	}
	if got := Report([]Program{prog("herdr", "herdr 0.9.4")}, ""); !strings.Contains(got, "[太舊] herdr 0.9.4：需要 0.9.5 以上") {
		t.Errorf("old report:\n%s", got)
	}
	if got := Report([]Program{prog("herdr", "herdr 0.9.5")}, ""); !strings.Contains(got, "[正常] herdr 0.9.5") {
		t.Errorf("ok report:\n%s", got)
	}
	if got := Report([]Program{prog("herdr", "herdr 0.9.5")}, "boom"); !strings.Contains(got, "[連不上] herdr 0.9.5 已安裝，但 named pipe 連不上，主要功能不能用：boom") {
		t.Errorf("unreachable report:\n%s", got)
	}
}

func TestProgramsHerdrFirst(t *testing.T) {
	if len(Programs) != 5 || Programs[0].Name != "herdr" || Programs[0].Winget != "Herdr.Herdr" {
		t.Fatalf("Programs = %+v", Programs)
	}
}
