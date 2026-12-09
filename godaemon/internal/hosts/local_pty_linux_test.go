//go:build linux

package hosts

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestALocalProbeChildHasNoControllingTerminal(t *testing.T) {
	const inPty = "AM_I1411_IN_PTY"
	if os.Getenv(inPty) == "" {
		rerunUnderPty(t, inPty)
		return
	}
	run, err := ShLocal(`if (exec 3</dev/tty) 2>/dev/null; then echo TTY; else echo NOTTY; fi`, 10*time.Second)
	if err != nil || run.TimedOut {
		t.Fatalf("probe failed: %+v %v", run, err)
	}
	if got := strings.TrimSpace(string(run.Stdout)); got != "NOTTY" {
		t.Fatalf("the local probe child still has a controlling terminal: %q", got)
	}
}

func rerunUnderPty(t *testing.T, marker string) {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open ptmx: %v", err)
	}
	defer unix.Close(master)
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("pty number: %v", err)
	}
	slave, err := unix.Open(fmt.Sprintf("/dev/pts/%d", n), unix.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open pty slave: %v", err)
	}
	defer unix.Close(slave)
	name := "TestALocalProbeChildHasNoControllingTerminal"
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.v")
	cmd.Env = append(os.Environ(), marker+"=1")
	cmd.Stdin = os.NewFile(uintptr(slave), "pty-slave")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+name) {
		t.Fatalf("rerun under a pty session failed: %v\n%s", err, out)
	}
}
