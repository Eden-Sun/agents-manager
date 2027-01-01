package tools

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestProcessMatchesCLIWindowsAndLinux(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		name string
		proc ports.HerdrProcessInfo
		cli  string
		want bool
	}{
		{"linux direct path", ports.HerdrProcessInfo{Argv: []string{"/usr/local/bin/claude", "--resume"}}, "claude", true},
		{"linux argv0 match", ports.HerdrProcessInfo{Argv: []string{"node", "/opt/cli.js"}, Argv0: s("/home/me/.local/bin/claude")}, "claude", true},
		{"linux bare name", ports.HerdrProcessInfo{Argv: []string{"claude"}}, "claude", true},
		{"linux prefix mismatch", ports.HerdrProcessInfo{Argv: []string{"claude-code"}}, "claude", false},
		{"linux shell command string", ports.HerdrProcessInfo{Argv: []string{"/bin/zsh", "-c", "echo claude"}}, "claude", false},
		{"linux parent dir name", ports.HerdrProcessInfo{Argv: []string{"/srv/claude/bin/node"}}, "claude", false},
		{"windows exe backslash", ports.HerdrProcessInfo{Argv: []string{`C:\Users\me\.local\bin\claude.exe`, "auth", "login"}}, "claude", true},
		{"windows uppercase exe", ports.HerdrProcessInfo{Argv: []string{`C:\BIN\CLAUDE.EXE`}}, "claude", true},
		{"windows argv0 exe", ports.HerdrProcessInfo{Argv0: s(`C:\Users\me\claude.exe`)}, "claude", true},
		{"windows node running codex.js", ports.HerdrProcessInfo{Argv: []string{`C:\Program Files\nodejs\node.exe`, `C:\Users\me\AppData\Roaming\npm\node_modules\@openai\codex\bin\codex.js`, "login", "--device-auth"}}, "codex", true},
		{"windows cmd wrapper", ports.HerdrProcessInfo{Argv: []string{`C:\Windows\System32\cmd.exe`, "/c", `C:\Users\me\AppData\Roaming\npm\codex.cmd`, "login"}}, "codex", true},
		{"windows cmd /c quoted command line", ports.HerdrProcessInfo{Argv: []string{`C:\Windows\system32\cmd.exe`, "/d", "/s", "/c", `""C:\npm\prefix\codex.cmd" login --device-auth"`}}, "codex", true},
		{"windows cmd /c space path", ports.HerdrProcessInfo{Argv: []string{`C:\Windows\system32\cmd.exe`, "/c", `"C:\Program Files\codex\codex.cmd" login`}}, "codex", true},
		{"windows cmd /c echo mismatch", ports.HerdrProcessInfo{Argv: []string{`C:\Windows\system32\cmd.exe`, "/c", "echo codex"}}, "codex", false},
		{"windows ps1 script", ports.HerdrProcessInfo{Argv: []string{"pwsh.exe", "-File", `C:\tools\CODEX.PS1`, "login"}}, "codex", true},
		{"windows forward slash exe", ports.HerdrProcessInfo{Argv: []string{"C:/tools/agy.exe"}}, "agy", true},
		{"windows parent dir mismatch", ports.HerdrProcessInfo{Argv: []string{`C:\claude\node.exe`, `C:\other\app.js`}}, "claude", false},
		{"windows unrelated exe", ports.HerdrProcessInfo{Argv: []string{`C:\tools\claude-code.exe`}}, "claude", false},
		{"empty cli", ports.HerdrProcessInfo{Argv: []string{"claude.exe"}}, "", false},
	}
	for _, tc := range cases {
		if got := ProcessMatchesCLI(tc.proc, tc.cli); got != tc.want {
			t.Errorf("%s: got %v, want %v (proc=%+v cli=%q)", tc.name, got, tc.want, tc.proc, tc.cli)
		}
	}
}
