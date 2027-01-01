//go:build windows

package hook

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/clihooks"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "hook" {
		os.Exit(Run(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func shortName(path string) string {
	from, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	buf := make([]uint16, 1024)
	n, err := syscall.GetShortPathName(from, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return path
	}
	return syscall.UTF16ToString(buf[:n])
}

func TestTheWrittenAgyCommandRunsUnderEveryLauncher(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "sp ace é")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "agents-managerd.exe")
	src, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(exe, os.O_CREATE|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	raw := func(line string) *exec.Cmd {
		cmd := exec.Command("cmd.exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
		return cmd
	}
	run := func(way string, cmd *exec.Cmd) {
		cmd.Env = append(os.Environ(), "AM_BOT_ID="+agy.ProbeBot, "AM_HOOK_TOKEN=t", "AM_INSTANCE=", "AM_PORT=1")
		cmd.Stdin = strings.NewReader(`{"toolCall":{"name":"run_command","args":{"CommandLine":"kill -9 -1"}}}`)
		start := time.Now()
		out, err := cmd.Output()
		t.Logf("%s took %s", way, time.Since(start))
		if err != nil || !strings.Contains(string(out), `"deny"`) {
			t.Errorf("%s: %q %v", way, out, err)
		}
	}
	program, quoted := clihooks.WindowsAgyProgram(shortName, exe)
	if quoted {
		t.Fatalf("no short name on this volume: %s", program)
	}
	command := clihooks.WindowsAgyCommand(program, dir, "", "PreToolUse")
	run("cmd /c", raw("cmd.exe /d /s /c \""+command+"\""))
	run("powershell -Command", exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command))
	run("exec cmd /c", exec.Command("cmd.exe", "/c", command))
	long, _ := clihooks.WindowsAgyProgram(func(p string) string { return p }, exe)
	run("quoted cmd /c", raw("cmd.exe /d /s /c \""+clihooks.WindowsAgyCommand(long, dir, "", "PreToolUse")+"\""))
}
