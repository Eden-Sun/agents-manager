package deploynow

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scheduler")
	must(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755))
	return path
}

func recordArgvAndRuntimeDir(log string) string {
	return `printf '%s\n' "$*" "XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-}" >> '` + log + `'` + "\n"
}

func TestALinuxKickStartsTheSystemdUserUnitWithoutBlocking(t *testing.T) {
	log := filepath.Join(t.TempDir(), "systemctl.log")
	k := systemdKick(4242, false)
	k.Program = writeScript(t, recordArgvAndRuntimeDir(log))
	if err := k.Kick(context.Background()); err != nil {
		t.Fatalf("kick: %v", err)
	}
	got, err := os.ReadFile(log)
	must(t, err)
	want := "--user start --no-block com.agm.daemon-update.service\nXDG_RUNTIME_DIR=/run/user/4242\n"
	if string(got) != want {
		t.Fatalf("systemctl saw\n%q\nwant\n%q", got, want)
	}
}

func TestALinuxKickKeepsAnExistingRuntimeDirAndReportsSystemctlErrors(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/7777")
	log := filepath.Join(t.TempDir(), "systemctl.log")

	k := systemdKick(4242, true)
	k.Program = writeScript(t, recordArgvAndRuntimeDir(log)+"printf '%s' 'Unit com.agm.daemon-update.service not found.' >&2\nexit 5\n")
	err := k.Kick(context.Background())
	if err == nil || err.Error() != "Unit com.agm.daemon-update.service not found." {
		t.Fatalf("kick error = %v, want systemctl's own stderr message", err)
	}
	got, readErr := os.ReadFile(log)
	must(t, readErr)
	if !strings.HasSuffix(string(got), "XDG_RUNTIME_DIR=/run/user/7777\n") {
		t.Fatalf("systemctl saw %q, want the inherited XDG_RUNTIME_DIR", got)
	}

	silent := systemdKick(4242, true)
	silent.Program = writeScript(t, "exit 5\n")
	err = silent.Kick(context.Background())
	if err == nil || !strings.HasSuffix(err.Error(), "--user start --no-block com.agm.daemon-update.service rc=Some(5)") {
		t.Fatalf("kick error = %v, want the argv and rc=Some(5)", err)
	}
}

func TestEachHostKicksItsOwnScheduler(t *testing.T) {
	mac := launchdKick(501)
	if mac.Program != "launchctl" || !slices.Equal(mac.Args, []string{"kickstart", "gui/501/com.agm.daemon-update"}) || len(mac.Env) != 0 {
		t.Fatalf("launchd kick = %+v, want launchctl kickstart gui/501/com.agm.daemon-update with no env", mac)
	}
	want := "launchctl"
	switch runtime.GOOS {
	case "linux":
		want = "systemctl"
	case "windows":
		want = ""
	}
	if got := SchedulerKickForThisHost().Program; got != want {
		t.Fatalf("this host kicks %q, want %q on %s", got, want, runtime.GOOS)
	}
}

func TestAKickThatNeverReturnsIsStoppedWithARetryableError(t *testing.T) {
	k := SchedulerKick{Program: writeScript(t, "exec sleep 30\n"), Timeout: 200 * time.Millisecond}
	started := time.Now()
	err := k.Kick(context.Background())
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "沒有回來") {
		t.Fatalf("kick error = %v, want the timeout message", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("kick ran for %s; the 200ms timeout did not stop it", elapsed)
	}
}
