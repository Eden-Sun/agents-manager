//go:build unix

package memproc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func runSh(t *testing.T, script string) string {
	t.Helper()
	out, _ := exec.Command("/bin/sh", "-c", script).Output()
	return string(out)
}

func TestKillScriptStopsAtTheCheckWhenThePIDChanged(t *testing.T) {
	me := int32(os.Getpid())
	started := strings.TrimSpace(runSh(t, "ps -o lstart= -p "+itoa32(me)+" 2>/dev/null | tr -s ' ' | sed -e 's/^ *//' -e 's/ *$//'"))
	if started == "" {
		t.Skip("this machine's ps cannot read our own lstart")
	}
	same := &killTarget{pid: me, exe: "x", freed: 1, started: started}
	out := runSh(t, killScript(same, "TERM"))
	if !strings.Contains(out, "AM_KILLED") || strings.Contains(out, "AM_PID_CHANGED") {
		t.Fatalf("same identity: %q", out)
	}
	other := &killTarget{pid: me, exe: "x", freed: 1, started: "Wed Sep 24 10:00:05 2026"}
	out = runSh(t, killScript(other, "TERM"))
	if !strings.Contains(out, "AM_PID_CHANGED") || strings.Contains(out, "AM_KILLED") {
		t.Fatalf("changed identity: %q", out)
	}
}

func TestADescendantWhoseStartTimeChangedIsNotSignalled(t *testing.T) {
	a := exec.Command("sleep", "30")
	b := exec.Command("sleep", "30")
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(); err != nil {
		_ = a.Process.Kill()
		t.Fatal(err)
	}
	pa, pb := int32(a.Process.Pid), int32(b.Process.Pid)
	real := strings.TrimSpace(runSh(t, "ps -o lstart= -p "+itoa32(pa)+" 2>/dev/null | tr -s ' ' | sed -e 's/^ *//' -e 's/ *$//'"))
	if real == "" {
		_ = a.Process.Kill()
		_ = b.Process.Kill()
		t.Skip("this machine's ps cannot read lstart")
	}
	target := &killTarget{
		pid:     pa,
		exe:     "sleep",
		freed:   1,
		set:     []killMember{{pid: pa, started: real}, {pid: pb, started: "Wed Sep 24 10:00:05 1999"}},
		started: real,
	}
	out := runSh(t, killScript(target, "TERM"))
	_ = a.Wait()
	bAlive := runSh(t, "kill -0 "+itoa32(pb)+" 2>/dev/null && echo alive") != ""
	_ = b.Process.Kill()
	_ = b.Wait()
	if !strings.Contains(out, "AM_KILLED") {
		t.Fatalf("out %q", out)
	}
	if !strings.Contains(out, itoa32(pa)) {
		t.Fatalf("A must get the signal: %q", out)
	}
	if strings.Contains(out, itoa32(pb)) {
		t.Fatalf("B's start time differs, must not be signalled: %q", out)
	}
	if !bAlive {
		t.Fatal("B still alive")
	}
}

func TestPSTreeEnvSurvivesAFailingMacOSEnvPS(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("uname", "#!/bin/sh\necho Darwin\n")
	write("ps", "#!/bin/sh\ncase \"$1\" in -*E*) exit 1 ;; esac\necho '  1     0  1000 /sbin/launchd'\n")
	cmd := exec.Command("/bin/sh", "-c", psTreeEnv)
	cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("script must exit 0: %v", err)
	}
	if !strings.Contains(string(out), "/sbin/launchd") {
		t.Fatalf("tree missing: %q", out)
	}
	if !strings.Contains(psTreeEnv, "ps -AEwwo pid=,args=") {
		t.Fatal("macOS env section must use -A")
	}
}

func itoa32(v int32) string {
	return strconv.FormatInt(int64(v), 10)
}

func TestPSTreeEnvLinuxUsesOnePythonProcessWhenAvailable(t *testing.T) {
	for _, want := range []string{"command -v python3", "import glob, base64", "---AM-LINUX-ENV---"} {
		if !strings.Contains(psTreeEnv, want) {
			t.Fatalf("missing %q", want)
		}
	}
}
