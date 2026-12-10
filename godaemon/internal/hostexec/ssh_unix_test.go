//go:build unix

package hostexec

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSSHDefaultsToTheSSHBinaryAndRefusesACanceledStart(t *testing.T) {
	t.Parallel()
	if (SSH{}).program() != "ssh" || (SSH{Program: "sh"}).program() != "sh" {
		t.Fatal("program")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if mp, err := (SSH{Program: "sh"}).StartMaster(ctx, "h", []string{"-c", "sleep 5"}); err == nil || mp != nil {
		t.Fatal("a canceled start must not spawn")
	}
	if mp, err := (SSH{Program: "/nonexistent/ssh"}).StartMaster(context.Background(), "h", nil); err == nil || mp != nil || !strings.Contains(err.Error(), "spawn ssh master") {
		t.Fatalf("a missing binary is reported: %v", err)
	}
}

func TestSSHMasterReportsItsExitAndControlReturnsTheOutput(t *testing.T) {
	t.Parallel()
	mp, err := (SSH{Program: "sh"}).StartMaster(context.Background(), "h", []string{"-c", "echo oops >&2; exit 0"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-mp.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the master exit must close Done")
	}
	if mp.Pid() <= 0 {
		t.Fatal("pid")
	}
	mp.Kill()
	out, err := (SSH{Program: "sh"}).Control(context.Background(), []string{"-c", "echo forwarded"})
	if err != nil || strings.TrimSpace(string(out)) != "forwarded" {
		t.Fatalf("%q %v", out, err)
	}
}
