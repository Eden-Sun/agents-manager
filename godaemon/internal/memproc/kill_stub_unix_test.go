//go:build unix

package memproc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const stubKillPrelude = "kill() { printf 'SIG %s\\n' \"$*\"; }\n"

func runKillScriptWithStubPS(t *testing.T, target *killTarget, lstarts map[int32]string) string {
	t.Helper()
	dir := t.TempDir()
	var table strings.Builder
	table.WriteString("#!/bin/sh\ncase \"$4\" in\n")
	for pid, st := range lstarts {
		table.WriteString("  " + itoa32(pid) + ") echo '" + st + "';;\n")
	}
	table.WriteString("esac\n")
	ps := filepath.Join(dir, "ps")
	if err := os.WriteFile(ps, []byte(table.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", stubKillPrelude+killScript(target, "TERM"))
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("script: %v", err)
	}
	return string(out)
}

func TestKillScriptSendsNoSignalWhenTheTargetPIDWasReusedBeforeTheCheck(t *testing.T) {
	target := &killTarget{pid: 404, exe: "zsh", freed: 1, started: "Wed Sep 24 10:00:04 2026"}
	out := runKillScriptWithStubPS(t, target, map[int32]string{404: "Wed Sep 24 10:09:59 2026"})
	if !strings.Contains(out, "AM_PID_CHANGED") {
		t.Fatalf("a reused pid must be reported as changed: %q", out)
	}
	if strings.Contains(out, "SIG ") || strings.Contains(out, "AM_KILLED") {
		t.Fatalf("a reused pid must receive no signal: %q", out)
	}
}

func TestKillScriptSignalsOnlyDescendantsWhoseStartTimeStillMatches(t *testing.T) {
	target := &killTarget{
		pid: 404, exe: "zsh", freed: 1, started: "Wed Sep 24 10:00:04 2026",
		set: []killMember{
			{pid: 404, started: "Wed Sep 24 10:00:04 2026"},
			{pid: 405, started: "Wed Sep 24 10:00:05 2026"},
			{pid: 406, started: "Wed Sep 24 10:00:06 2026"},
		},
	}
	out := runKillScriptWithStubPS(t, target, map[int32]string{
		404: "Wed Sep 24 10:00:04 2026",
		405: "Wed Sep 24 10:00:05 2026",
		406: "Wed Sep 24 10:30:00 2026",
	})
	for _, want := range []string{"AM_KILLED 404 405\n", "SIG -STOP 404 405\n", "SIG -TERM 404 405\n", "SIG -CONT 404 405\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "AM_PID_CHANGED") || strings.Contains(out, "406") {
		t.Fatalf("a descendant whose start time changed must not be signalled: %q", out)
	}
}
