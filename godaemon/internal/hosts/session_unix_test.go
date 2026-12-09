//go:build unix

package hosts

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeFake(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

type sessionRun struct {
	root, home, bin, log string
}

func newSessionRun(t *testing.T) sessionRun {
	t.Helper()
	root, err := os.MkdirTemp("", "am-rs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	r := sessionRun{root: root, home: filepath.Join(root, "home & files"), bin: filepath.Join(root, "bin & tools"), log: filepath.Join(root, "log")}
	for _, d := range []string{r.home, r.bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sockDir := filepath.Join(r.home, ".config/herdr/sessions/test")
	if err := os.MkdirAll(sockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(sockDir, "herdr.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return r
}

func (r sessionRun) execScript(t *testing.T, script string, extra map[string]string) (string, string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{"PATH=" + r.bin + ":/usr/bin:/bin", "HOME=" + r.home, "AM_LOG=" + r.log}
	for k, v := range extra {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, _ := cmd.CombinedOutput()
	calls, _ := os.ReadFile(r.log)
	return string(out), string(calls)
}

func linuxSessionRun(t *testing.T, unit, startOK, running bool) (string, string) {
	t.Helper()
	r := newSessionRun(t)
	up := filepath.Join(r.root, "up")
	if running {
		if err := os.WriteFile(up, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFake(t, r.bin, "herdr", `echo "herdr $*" >> "$AM_LOG"
[ "$1" = session ] && [ "$2" = list ] && [ -f `+up+` ] && echo "test running"
[ "$3" = server ] && touch `+up+`
exit 0`)
	writeFake(t, r.bin, "uname", "echo Linux")
	writeFake(t, r.bin, "stat", "exit 1")
	cat, start := 1, 1
	if unit {
		cat = 0
	}
	if startOK {
		start = 0
	}
	writeFake(t, r.bin, "systemctl", `echo "systemctl $* XDG_RUNTIME_DIR=$XDG_RUNTIME_DIR" >> "$AM_LOG"
case "$2" in
  cat) exit `+strconv.Itoa(cat)+` ;;
  start) [ `+strconv.Itoa(start)+` = 0 ] && touch `+up+`; [ `+strconv.Itoa(start)+` = 0 ] || echo "Failed to start herdr@test.service" >&2; exit `+strconv.Itoa(start)+` ;;
esac
exit 0`)
	writeFake(t, r.bin, "sleep", "/bin/sleep 0.05")
	cfg := HostCfg{Name: "lx1", SSH: "lx1.invalid", HerdrSession: "test", SSHPort: SSHDefaultPort}
	return r.execScript(t, RemoteSessionScript(cfg, false), nil)
}

func TestAnInstalledSystemdUnitOwnsTheServer(t *testing.T) {
	out, calls := linuxSessionRun(t, true, true, false)
	if !strings.Contains(out, "AM_MODE=systemd\n") || !strings.Contains(out, "AM_OK=1") {
		t.Fatalf("out:\n%s", out)
	}
	if !strings.Contains(calls, "systemctl --user start herdr@test.service") || !strings.Contains(calls, "XDG_RUNTIME_DIR=/run/user/") {
		t.Fatalf("calls:\n%s", calls)
	}
	if strings.Contains(calls, "--session test server") {
		t.Fatalf("unit started the server, nohup must not start another:\n%s", calls)
	}
}

func TestWithoutTheUnitOrWhenItFailsTheServerIsStartedTheOldWay(t *testing.T) {
	out, calls := linuxSessionRun(t, false, true, false)
	if !strings.Contains(out, "AM_MODE=nohup") || !strings.Contains(out, "AM_OK=1") {
		t.Fatalf("out:\n%s", out)
	}
	if strings.Contains(calls, "--user start") || !strings.Contains(calls, "herdr --session test server") {
		t.Fatalf("calls:\n%s", calls)
	}

	out, calls = linuxSessionRun(t, true, false, false)
	if !strings.Contains(out, "AM_MODE=nohup-fallback systemctl: Failed to start herdr@test.service") || !strings.Contains(out, "AM_OK=1") {
		t.Fatalf("out:\n%s", out)
	}
	if !strings.Contains(calls, "herdr --session test server") {
		t.Fatalf("calls:\n%s", calls)
	}
}

func TestARunningServerIsLeftAlone(t *testing.T) {
	out, calls := linuxSessionRun(t, true, true, true)
	if !strings.Contains(out, "AM_MODE=systemd-existing") || !strings.Contains(out, "AM_OK=1") {
		t.Fatalf("out:\n%s", out)
	}
	if strings.Contains(calls, "--user start") || strings.Contains(calls, "server stop") || strings.Contains(calls, "test server") {
		t.Fatalf("calls:\n%s", calls)
	}
}

func darwinSessionBins(t *testing.T, r sessionRun) {
	t.Helper()
	writeFake(t, r.bin, "herdr", `echo "herdr $*" >> "$AM_LOG"; [ "$1" = session ] && [ "$2" = list ] && echo "test running"; exit 0`)
	writeFake(t, r.bin, "uname", "echo Darwin")
	writeFake(t, r.bin, "stat", "id -un")
	writeFake(t, r.bin, "sleep", "exit 0")
}

func TestARunningSharedSessionIsNeverStoppedOrHandedToLaunchd(t *testing.T) {
	r := newSessionRun(t)
	darwinSessionBins(t, r)
	writeFake(t, r.bin, "launchctl", `echo "launchctl $*" >> "$AM_LOG"; [ "$1" = print ] && exit 1; exit 0`)
	cfg := HostCfg{Name: "sh1", SSH: "sh1.invalid", HerdrSession: "test", SharedSession: true, SSHPort: SSHDefaultPort}
	out, calls := r.execScript(t, RemoteSessionScript(cfg, true), nil)
	if !strings.Contains(out, "AM_MODE=shared-running") || !strings.Contains(out, "AM_OK=1") {
		t.Fatalf("out:\n%s", out)
	}
	if strings.Contains(calls, "server stop") || strings.Contains(calls, "launchctl bootstrap") {
		t.Fatalf("calls:\n%s", calls)
	}

	r2 := newSessionRun(t)
	darwinSessionBins(t, r2)
	writeFake(t, r2.bin, "launchctl", `echo "launchctl $*" >> "$AM_LOG"; [ "$1" = print ] && exit 1; exit 0`)
	cfg.SharedSession = false
	_, calls = r2.execScript(t, RemoteSessionScript(cfg, false), nil)
	if !strings.Contains(calls, "server stop") {
		t.Fatalf("control (not shared) must hand to launchd by stopping the old server:\n%s", calls)
	}
}

func TestGeneratedLaunchdPlistEscapesXMLAndIsPrivate(t *testing.T) {
	r := newSessionRun(t)
	darwinSessionBins(t, r)
	capture := filepath.Join(r.root, "captured.plist")
	writeFake(t, r.bin, "launchctl", `echo "launchctl $*" >> "$AM_LOG"; [ "$1" = print ] && exit 1; [ "$1" = bootstrap ] && cp "$3" "$AM_CAPTURE"; exit 0`)
	cfg := HostCfg{Name: "sh1", SSH: "sh1.invalid", HerdrSession: "test", SSHPort: SSHDefaultPort}
	out, _ := r.execScript(t, "umask 000; "+RemoteSessionScript(cfg, false), map[string]string{"AM_CAPTURE": capture})
	plist, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("no plist captured: %v\n%s", err, out)
	}
	bin := filepath.Join(r.bin, "herdr")
	escaped := strings.ReplaceAll(bin, "&", "&amp;")
	if !strings.Contains(string(plist), escaped) || strings.Contains(string(plist), bin) {
		t.Fatalf("plist must XML-escape the executable path:\n%s", plist)
	}
	fi, err := os.Stat(capture)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("plist must not be group/world accessible: %o", fi.Mode().Perm())
	}
	dfi, err := os.Stat(filepath.Join(r.home, "Library/LaunchAgents"))
	if err != nil {
		t.Fatal(err)
	}
	if dfi.Mode().Perm()&0o022 != 0 {
		t.Fatalf("LaunchAgents must not be group/world writable: %o", dfi.Mode().Perm())
	}
}
