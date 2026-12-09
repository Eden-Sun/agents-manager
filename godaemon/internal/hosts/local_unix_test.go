//go:build unix

package hosts

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func survivors(t *testing.T, marker string) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		out, err := exec.Command("/bin/ps", "-axo", "command").Output()
		if err != nil {
			t.Fatalf("ps: %v", err)
		}
		var alive []string
		for _, l := range strings.Split(string(out), "\n") {
			if strings.Contains(l, marker) && !strings.Contains(l, "ps ") {
				alive = append(alive, l)
			}
		}
		if len(alive) == 0 || time.Now().After(deadline) {
			return alive
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAStalledStdinWriteIsBoundedByTheTimeout(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30")
	data := make([]byte, 8*1024*1024)
	started := time.Now()
	_, timedOut, err := RunWithStdin(cmd, data, 500*time.Millisecond)
	if err != nil || !timedOut {
		t.Fatalf("want timeout, got timedOut=%v err=%v", timedOut, err)
	}
	if time.Since(started) > 25*time.Second {
		t.Fatal("the stalled write must return at the timeout")
	}
}

func TestAStalledScriptWriteIsBoundedByTheExecTimeout(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30")
	script := "# " + strings.Repeat("x", 8*1024*1024) + "\n"
	started := time.Now()
	_, err := RunScriptOverStdin(cmd, script, 500*time.Millisecond, "h")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want a timeout error, got %v", err)
	}
	if time.Since(started) > 25*time.Second {
		t.Fatal("the stalled script write must return at the timeout")
	}
}

func TestTheScriptReachesShAndFailuresCarryStderr(t *testing.T) {
	out, err := RunScriptOverStdin(exec.Command("/bin/sh", "-s"), "printf hi", 10*time.Second, "h")
	if err != nil || out != "hi" {
		t.Fatalf("got %q %v", out, err)
	}
	_, err = RunScriptOverStdin(exec.Command("/bin/sh", "-s"), "echo boom >&2; exit 3", 10*time.Second, "h")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("stderr must be carried: %v", err)
	}
}

func TestStdinDataReachesTheChildAndItsOutputComesBack(t *testing.T) {
	run, timedOut, err := RunWithStdin(exec.Command("sh", "-c", "wc -c"), make([]byte, 300_000), 10*time.Second)
	if err != nil || timedOut {
		t.Fatalf("timedOut=%v err=%v", timedOut, err)
	}
	if run.Wrote != nil {
		t.Fatal(run.Wrote)
	}
	if got := strings.TrimSpace(string(run.Stdout)); got != "300000" {
		t.Fatalf("got %q", got)
	}
}

func TestATimedOutLocalProbeLeavesNothingRunning(t *testing.T) {
	marker := fmt.Sprintf("am-local-probe-%d", time.Now().UnixNano())
	script := fmt.Sprintf("sleep 30 # %s\nsleep 30 # %s", marker, marker)
	started := time.Now()
	_, err := ShLocalStdout(script, 300*time.Millisecond, "probe")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want a timeout, got %v", err)
	}
	if time.Since(started) > 25*time.Second {
		t.Fatal("the probe must return at the timeout")
	}
	if alive := survivors(t, marker); len(alive) != 0 {
		t.Fatalf("children survived the timeout: %v", alive)
	}
}

func TestALocalProbeReturnsItsStdout(t *testing.T) {
	out, err := ShLocalStdout("printf ok", 10*time.Second, "probe")
	if err != nil || out != "ok" {
		t.Fatalf("got %q %v", out, err)
	}
}

func TestATimedOutLocalRunKeepsWhatItPrintedBeforeTheTimeout(t *testing.T) {
	marker := fmt.Sprintf("am-partial-%d", time.Now().UnixNano())
	script := fmt.Sprintf("echo 'Authentication required'; echo warn >&2; sleep 30 # %s", marker)
	started := time.Now()
	run, err := ShLocal(script, 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !run.TimedOut || run.Status != nil {
		t.Fatalf("want a timeout without status: %+v", run)
	}
	if !strings.Contains(string(run.Stdout), "Authentication required") {
		t.Fatalf("stdout %q", run.Stdout)
	}
	if !strings.Contains(string(run.Stderr), "warn") {
		t.Fatalf("stderr %q", run.Stderr)
	}
	if time.Since(started) > 25*time.Second {
		t.Fatal("the run must return at the timeout")
	}
	ok, err := ShLocal("printf out; printf err >&2; exit 3", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if ok.TimedOut || ok.Status == nil || ok.Status.ExitCode() != 3 {
		t.Fatalf("status %+v", ok)
	}
	if string(ok.Stdout) != "out" || string(ok.Stderr) != "err" {
		t.Fatalf("out=%q err=%q", ok.Stdout, ok.Stderr)
	}
	if held, _ := ShLocal("sleep 30", 200*time.Millisecond); !held.TimedOut {
		t.Fatal("a hung command must time out")
	}
}

func TestShLocalTimeoutKillsTheChild(t *testing.T) {
	marker := fmt.Sprintf("am-sh-local-%d", time.Now().UnixNano())
	script := fmt.Sprintf("sleep 30 # %s\nsleep 30 # %s", marker, marker)
	started := time.Now()
	run, err := ShLocal(script, 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !run.TimedOut {
		t.Fatal("expected a timeout")
	}
	if time.Since(started) > 25*time.Second {
		t.Fatal("the child was not killed at the timeout")
	}
	if alive := survivors(t, marker); len(alive) != 0 {
		t.Fatalf("children survived the timeout: %v", alive)
	}
	ok, err := ShLocal("printf hi; exit 3", 5*time.Second)
	if err != nil || ok.TimedOut || ok.Status.ExitCode() != 3 || string(ok.Stdout) != "hi" {
		t.Fatalf("got %+v %v", ok, err)
	}
}

func TestMacosLocalShLocalDrainsStdoutAndStderrConcurrently(t *testing.T) {
	run, err := ShLocal(`head -c 200000 /dev/zero | tr '\0' x >&2; printf done`, 3*time.Second)
	if err != nil || run.TimedOut || run.Status == nil || !run.Status.Success() {
		t.Fatalf("large stderr must not deadlock until timeout: %+v %v", run, err)
	}
	if string(run.Stdout) != "done" || len(run.Stderr) != 200_000 || strings.Trim(string(run.Stderr), "x") != "" {
		t.Fatalf("stdout=%q stderr=%d bytes", run.Stdout, len(run.Stderr))
	}
}
