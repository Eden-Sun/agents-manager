//go:build unix

package remotecargo

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func readEvents(t *testing.T, data string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(data, eventFile))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func TestARemoteBuildWithinTheLimitReturnsItsOwnResult(t *testing.T) {
	f := newFakeRemote(t, 60, "exit 101\n")
	var out, errw lockedBuf
	if rc := runOffload(f.offloadEnv(&out, &errw), []remoteCfg{f.cfg}, f.cwd, []string{"test"}, newDeadline(60), "call-rc101", EngineCargo); rc != 101 {
		t.Fatalf("cargo's own exit code must come back unchanged, got %d: %s", rc, errw.String())
	}
	writeExecFile(t, filepath.Join(f.base, "home", ".cargo", "bin", "cargo"), "exit 0\n")
	if rc := runOffload(f.offloadEnv(&out, &errw), []remoteCfg{f.cfg}, f.cwd, []string{"check"}, newDeadline(60), "call-rc0", EngineCargo); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, errw.String())
	}
}

func TestAReachableRemoteWhoseCargoFailsIsNotAFallback(t *testing.T) {
	f := newFakeRemote(t, 60, "exit 101\n")
	var out, errw lockedBuf
	if rc := runOffload(f.offloadEnv(&out, &errw), []remoteCfg{f.cfg}, f.cwd, []string{"test"}, newDeadline(60), "call-fail", EngineCargo); rc != 101 {
		t.Fatalf("cargo's own failure must come back as-is, not as a local run (125): rc=%d", rc)
	}
	h, ok := readHealth(f.data, f.cfg.targetLabel())
	if !ok || !h.Reachable || h.Reason != nil {
		t.Fatalf("the remote answered, so it is reachable: %+v %v", h, ok)
	}
	events := readEvents(t, f.data)
	if len(events) != 1 || !strings.Contains(events[0], `"outcome":"shared"`) || !strings.Contains(events[0], f.cfg.Host) {
		t.Fatalf("events = %v", events)
	}
}

func TestARemoteBuildOverTheLimitIsAbortedAndItsRemoteProcessesAreReaped(t *testing.T) {
	f := newFakeRemote(t, 3, "touch \"$PWD/../cargo-started-$$\"\nexec sleep 45\n")
	var out, errw lockedBuf
	started := time.Now()
	rc := runOffload(f.offloadEnv(&out, &errw), []remoteCfg{f.cfg}, f.cwd, []string{"test"}, newDeadline(f.cfg.TimeoutSecs), "call-over", EngineCargo)
	took := time.Since(started)
	if rc != 124 {
		t.Fatalf("over the limit must return 124 (not 125 = local, not 126 = failure), got %d: %s", rc, errw.String())
	}
	if took < 3*time.Second || took >= 60*time.Second {
		t.Fatalf("took %v: the abort must wait for the limit and then finish quickly", took)
	}
	pids := startedCargoPIDs(t, f.base)
	if len(pids) != 1 {
		t.Fatalf("the fake cargo must have started once: %v", pids)
	}
	guardWaitUntil(t, "the remote cargo to be reaped", func() bool { return syscall.Kill(pids[0], 0) != nil })
	owners, _ := filepath.Glob(filepath.Join(f.base, "rc", "*", "*.owner"))
	if len(owners) != 0 {
		t.Fatalf("the directory must be given back: %v", owners)
	}
}

func TestASharedWaitIsCappedUnderTest(t *testing.T) {
	f := newFakeRemote(t, 60, "exit 0\n")
	f.cfg.MaxConcurrent = 1
	holder := guardLeaseWith(t, f.base, guardTestHash, "job-1-1", admission{Max: 1, Jobs: 1, QueueWaitSecs: 30, Pool: 1})
	defer func() { _, _ = holder.finish() }()

	e := f.offloadEnv(io.Discard, io.Discard)
	e.host.waits = &waitLimits{shared: 2, queue: 2}
	started := time.Now()
	rc := runOffload(e, []remoteCfg{f.cfg}, f.cwd, []string{"test"}, newDeadline(60), "call-capped", EngineCargo)
	took := time.Since(started)
	if rc != exitRunLocally {
		t.Fatalf("shared waited out, then the single slot is still taken: want run locally (125), got %d", rc)
	}
	if took < time.Second {
		t.Fatalf("the shared wait must really happen: %v", took)
	}
	if took >= 30*time.Second {
		t.Fatalf("the shared wait was not capped: %v", took)
	}
}

func TestConcurrentCallsFromDifferentWorktreesNeverExceedTheRemoteCap(t *testing.T) {
	f := newFakeRemote(t, 60, "exit 0\n")
	marks := filepath.Join(f.base, "running")
	if err := os.MkdirAll(marks, 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("touch '%[1]s/'$$\nls '%[1]s' | wc -l >> '%[1]s.log'\nsleep 2\nrm -f '%[1]s/'$$\nexit 0\n", marks)
	writeExecFile(t, filepath.Join(f.base, "home", ".cargo", "bin", "cargo"), body)
	f.cfg.MaxConcurrent = 2
	var wg sync.WaitGroup
	rcs := make([]int, 4)
	for i := range rcs {
		wt := filepath.Join(f.base, fmt.Sprintf("wt%d", i))
		if err := os.MkdirAll(wt, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, "Cargo.toml"), []byte(fmt.Sprintf("[package]\nname = \"wt%d\"\nversion = \"0.1.0\"\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(i int, wt string) {
			defer wg.Done()
			e := f.offloadEnv(io.Discard, io.Discard)
			e.host.waits = &waitLimits{shared: 0, queue: 60}
			rcs[i] = runOffload(e, []remoteCfg{f.cfg}, wt, []string{"test"}, newDeadline(60), fmt.Sprintf("call-wt-%d", i), EngineCargo)
		}(i, wt)
	}
	wg.Wait()
	for i, rc := range rcs {
		if rc != 0 {
			t.Fatalf("call %d rc = %d", i, rc)
		}
	}
	raw, err := os.ReadFile(filepath.Join(f.base, "running.log"))
	if err != nil {
		t.Fatal(err)
	}
	var seen []int
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var n int
		if _, err := fmt.Sscan(l, &n); err != nil {
			t.Fatalf("bad log line %q", l)
		}
		seen = append(seen, n)
	}
	if len(seen) != 4 {
		t.Fatalf("seen = %v", seen)
	}
	peak, sawTwo := 0, false
	for _, n := range seen {
		if n > peak {
			peak = n
		}
		if n == 2 {
			sawTwo = true
		}
	}
	if peak > 2 {
		t.Fatalf("more than the cap of 2 ran at once: %v", seen)
	}
	if !sawTwo {
		t.Fatalf("both slots should have been used: %v", seen)
	}
}

func TestEventWriteFailureOrLockContentionDoesNotChangeTheBuildResult(t *testing.T) {
	for _, busy := range []bool{false, true} {
		f := newFakeRemote(t, 60, "exit 0\n")
		lock := filepath.Join(f.data, eventLockFile)
		if err := os.MkdirAll(f.data, 0o755); err != nil {
			t.Fatal(err)
		}
		var held *os.File
		if busy {
			file, err := os.Create(lock)
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			held = file
		} else if err := os.Mkdir(lock, 0o755); err != nil {
			t.Fatal(err)
		}
		var out, errw lockedBuf
		rc := runOffload(f.offloadEnv(&out, &errw), []remoteCfg{f.cfg}, f.cwd, []string{"test"}, newDeadline(60), fmt.Sprintf("call-ev-%v", busy), EngineCargo)
		if rc != 0 {
			t.Fatalf("busy=%v: event writer must not change a successful build: rc=%d", busy, rc)
		}
		if _, err := os.Stat(filepath.Join(f.data, eventFile)); !os.IsNotExist(err) {
			t.Fatalf("busy=%v: no event may be written", busy)
		}
		if held != nil {
			_ = held.Close()
		}
		if !busy {
			_ = os.Remove(lock)
		}
	}
}
