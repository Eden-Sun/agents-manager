package loginassist

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type procHerdr struct {
	procs []ports.HerdrProcessInfo
	err   error
}

func (h procHerdr) PaneProcessInfo(context.Context, ports.HostFence, ports.SessionID, string) ([]ports.HerdrProcessInfo, error) {
	return h.procs, h.err
}

func TestForegroundPIDsMatchArgvOrArgv0ByFileNameAndKeepAMissingPIDLikeRust(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	s := func(v string) *string { return &v }
	herdr := procHerdr{procs: []ports.HerdrProcessInfo{
		{PID: n(10), Argv: []string{"/usr/local/bin/claude", "--resume"}},
		{PID: n(11), Argv: []string{"node", "/opt/cli.js"}, Argv0: s("/home/me/.local/bin/claude")},
		{Argv: []string{"claude"}},
		{PID: n(13), Argv: []string{"claude-code"}},
		{PID: n(14), Argv: []string{"/bin/zsh", "-c", "echo claude"}},
		{PID: n(15), Argv0: s("claude")},
		{PID: n(16), Argv: []string{"/srv/claude/bin/node"}},
	}}
	a, err := New(Deps{Shells: &fakeShells{}, Hosts: fakeHosts{}, Herdr: herdr, Outcome: &fakeOutcome{}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.foregroundPIDs(context.Background(), "local", "w1:p1", "claude")
	if err != nil {
		t.Fatal(err)
	}
	want := []pid{{known: true, n: 10}, {known: true, n: 11}, {}, {known: true, n: 15}}
	if !slices.Equal(got, want) {
		t.Fatalf("foreground pids = %+v, want %+v", got, want)
	}

	a.deps.Herdr = procHerdr{err: errors.New("herdr down")}
	if got, err := a.foregroundPIDs(context.Background(), "local", "w1:p1", "claude"); err != nil || len(got) != 0 {
		t.Fatalf("an unreadable pane is no foreground process and no error, like Rust: %v %v", got, err)
	}
	if _, err := a.foregroundPIDs(context.Background(), "nowhere", "w1:p1", "claude"); err == nil {
		t.Fatal("an unknown host must be a not-found error, like Rust")
	}
}

func TestForegroundPIDsMatchWindowsExeAndNodeScript(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	herdr := procHerdr{procs: []ports.HerdrProcessInfo{
		{PID: n(20), Argv: []string{`C:\Users\me\.local\bin\CLAUDE.EXE`, "auth", "login"}},
		{PID: n(21), Argv: []string{`C:\Program Files\nodejs\node.exe`, `C:\Users\me\AppData\Roaming\npm\node_modules\@openai\codex\bin\codex.js`, "login"}},
		{PID: n(22), Argv: []string{`C:\tools\claude-code.exe`}},
	}}
	a, err := New(Deps{Shells: &fakeShells{}, Hosts: fakeHosts{}, Herdr: herdr, Outcome: &fakeOutcome{}})
	if err != nil {
		t.Fatal(err)
	}
	gotClaude, err := a.foregroundPIDs(context.Background(), "local", "w1:p1", "claude")
	if err != nil || !slices.Equal(gotClaude, []pid{{known: true, n: 20}}) {
		t.Fatalf("claude pids = %+v, err=%v", gotClaude, err)
	}
	gotCodex, err := a.foregroundPIDs(context.Background(), "local", "w1:p1", "codex")
	if err != nil || !slices.Equal(gotCodex, []pid{{known: true, n: 21}}) {
		t.Fatalf("codex pids = %+v, err=%v", gotCodex, err)
	}
}
