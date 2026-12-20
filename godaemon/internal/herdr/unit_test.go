package herdr

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func retryBusy[T any](call func() (T, error)) (T, error) {
	var v T
	var err error
	for i := 0; i < 50; i++ {
		v, err = call()
		if err == nil || !strings.Contains(err.Error(), "text file busy") {
			return v, err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return v, err
}

func fakeSystemctl(t *testing.T, dir string, rc int, stderr string) (*UnitStart, string) {
	t.Helper()
	log := filepath.Join(dir, "systemctl.log")
	bin := filepath.Join(dir, "systemctl")
	writeScript(t, bin, "#!/bin/sh\nprintf '%s\\n' \"$*\" \"XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-}\" >> '"+log+"'\nprintf '%s' '"+stderr+"' >&2\nexit "+strconv.Itoa(rc)+"\n")
	u := SystemdUnitStart(4242, false, "agents-manager")
	u.Program = bin
	return u, log
}

func fakeHerdr(t *testing.T, dir string) (string, string) {
	t.Helper()
	log := filepath.Join(dir, "herdr.log")
	bin := filepath.Join(dir, "herdr")
	writeScript(t, bin, "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+log+"'\n")
	return bin, log
}

func readEventually(path string) string {
	for i := 0; i < 1500; i++ {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return string(b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return ""
}

func TestStartsTheSessionInstanceAndSuppliesTheRuntimeDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("systemd unit start is POSIX-only")
	}
	dir := t.TempDir()
	u, log := fakeSystemctl(t, dir, 0, "")
	if _, err := retryBusy(func() (struct{}, error) { return struct{}{}, u.Run() }); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if string(b) != "--user start herdr@agents-manager.service\nXDG_RUNTIME_DIR=/run/user/4242\n" {
		t.Fatalf("systemctl saw %q", b)
	}
	if len(SystemdUnitStart(4242, true, "agents-manager").Env) != 0 {
		t.Fatal("an existing XDG_RUNTIME_DIR must not be overwritten")
	}
}

func TestReportsWhyTheUnitDidNotStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("systemd unit start is POSIX-only")
	}
	dir := t.TempDir()
	u, _ := fakeSystemctl(t, dir, 5, "Unit herdr@agents-manager.service not found.")
	if _, err := retryBusy(func() (struct{}, error) { return struct{}{}, u.Run() }); err == nil || err.Error() != "Unit herdr@agents-manager.service not found." {
		t.Fatalf("err = %v", err)
	}
	u, _ = fakeSystemctl(t, dir, 1, "")
	if _, err := retryBusy(func() (struct{}, error) { return struct{}{}, u.Run() }); err == nil || !strings.HasSuffix(err.Error(), "start herdr@agents-manager.service rc=Some(1)") {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionNamesSystemdWouldRewriteAreNotSentToAUnit(t *testing.T) {
	for _, bad := range []string{"", "a/b", "a b", ".hidden", "中文", `a\x2d`} {
		if SystemdUnitStart(1, true, bad) != nil {
			t.Fatalf("%q must not get a unit", bad)
		}
	}
	for _, ok := range []string{"agents-manager", "am-attach-remote", "s_1.2"} {
		if SystemdUnitStart(1, true, ok) == nil {
			t.Fatalf("%q must get a unit", ok)
		}
	}
}

func TestAStartedUnitIsTheOnlyServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("systemd unit start is POSIX-only")
	}
	dir := t.TempDir()
	u, sysLog := fakeSystemctl(t, dir, 0, "")
	herdr, herdrLog := fakeHerdr(t, dir)
	got, err := runStart(u, dir, herdr)
	if err != nil || got != "systemd" {
		t.Fatalf("StartServer = %q, %v", got, err)
	}
	b, _ := os.ReadFile(sysLog)
	if !strings.HasPrefix(string(b), "--user start herdr@agents-manager.service\n") {
		t.Fatalf("systemctl log = %q", b)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(herdrLog); err == nil {
		t.Fatal("a started unit must not be followed by a direct spawn")
	}
}

func runStart(u *UnitStart, dir, herdr string) (string, error) {
	return retryBusy(func() (string, error) {
		return StartServer("agents-manager", filepath.Join(dir, "logs"), u, herdr)
	})
}

func TestFallsBackToSpawningWhenTheUnitCannotStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("systemd unit start is POSIX-only")
	}
	dir := t.TempDir()
	u, sysLog := fakeSystemctl(t, dir, 1, "Failed to connect to bus: No medium found")
	herdr, herdrLog := fakeHerdr(t, dir)
	got, err := runStart(u, dir, herdr)
	if err != nil || got != "spawn" {
		t.Fatalf("StartServer = %q, %v", got, err)
	}
	if _, err := os.Stat(sysLog); err != nil {
		t.Fatal("a unit must be tried first")
	}
	if b := readEventually(herdrLog); b != "--session agents-manager server\n" {
		t.Fatalf("herdr saw %q", b)
	}
	if err := os.Remove(herdrLog); err != nil {
		t.Fatal(err)
	}
	got, err = StartServer("x", filepath.Join(dir, "logs"), nil, herdr)
	if err != nil || got != "spawn" {
		t.Fatalf("StartServer(nil unit) = %q, %v", got, err)
	}
	if b := readEventually(herdrLog); b != "--session x server\n" {
		t.Fatalf("herdr saw %q", b)
	}
}

func TestOnlyLinuxHandsTheServerToSystemd(t *testing.T) {
	got := UnitStartForThisHost("agents-manager")
	if runtime.GOOS != "linux" {
		if got != nil {
			t.Fatal("non-Linux hosts must not use systemd")
		}
		return
	}
	if got == nil || got.Program != "systemctl" {
		t.Fatalf("unit = %#v", got)
	}
}
