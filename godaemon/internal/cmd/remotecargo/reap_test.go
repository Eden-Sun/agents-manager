//go:build unix

package remotecargo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func pidAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func TestGuardDeadHelperLeavesNoRunningRemoteProcessAndReleasesSharedLock(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := guardFakeHome(t, base)
	lease := guardLease(t, base, guardTestHash, "job-1-1")
	dir := lease.hs.Dir
	if !strings.HasSuffix(dir, "/shared") {
		t.Fatalf("dir = %s", dir)
	}
	run := guardSpawnRun(t, base, home, dir, lease.hs.Token)
	guardWaitUntil(t, "fake cargo to start", func() bool { return guardStarted(dir) })
	lock := dir + ".lock"
	lockFree := func() bool { return exec.Command("flock", "-n", lock, "true").Run() == nil }
	if lockFree() {
		t.Fatal("cargo is running: the guard must hold the lock")
	}
	if err := lease.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	lease.stdin = nil
	if err := guardWaitRun(t, run); err == nil {
		t.Fatal("the remote cargo must be stopped when the guard ends")
	}
	if code, err := lease.proc.Wait(); err != nil || code != 0 {
		t.Fatalf("guard exit = %d, %v", code, err)
	}
	if !lockFree() {
		t.Fatal("shared lock must be released after the guard ends")
	}
}

func TestGuardProcessThatLeftTheGroupIsReapedWhenTheLeaseEnds(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := guardFakeHome(t, base)
	writeExecFile(t, filepath.Join(home, ".cargo", "bin", "cargo"), "touch \"$PWD/../cargo-started-$$\"\nsetsid sleep 45 >/dev/null 2>&1 &\necho $! > \"$PWD/../escaped.pid\"\nexec sleep 45\n")
	holder := guardLease(t, base, guardTestHash, "job-1-1")
	lease := guardLease(t, base, guardTestHash, "job-2-2")
	dir := lease.hs.Dir
	run := guardSpawnRun(t, base, home, dir, lease.hs.Token)
	escapedPID := func() int {
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(dir), "escaped.pid"))
		if err != nil {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		return n
	}
	guardWaitUntil(t, "the escaped helper to be recorded", func() bool { return escapedPID() > 0 })
	pid := escapedPID()
	if !pidAlive(pid) {
		t.Fatal("the helper outside the group must be alive before the lease ends")
	}
	if err := lease.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	lease.stdin = nil
	if code, err := lease.proc.Wait(); err != nil || code != 0 {
		t.Fatalf("finish: %d %v", code, err)
	}
	guardWaitUntil(t, "the escaped helper to be reaped", func() bool { return !pidAlive(pid) })
	_ = run.Wait()
	_, _ = holder.finish()
}

func TestInterruptedHelperReapsTheRemoteGroupBeforeItExits(t *testing.T) {
	f := newFakeRemote(t, 0, "touch \"$PWD/../cargo-started-$$\"\nexec sleep 45\n")
	ctl := newDeadline(0)
	watching := make(chan struct{})
	started := make(chan bool, 1)
	go func() {
		defer close(watching)
		deadline := time.Now().Add(15 * time.Second)
		for len(startedCargoPIDs(t, f.base)) == 0 && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		started <- len(startedCargoPIDs(t, f.base)) > 0
		ctl.abort()
	}()
	var out, errw lockedBuf
	t0 := time.Now()
	rc := runOffload(f.offloadEnv(&out, &errw), []remoteCfg{f.cfg}, f.cwd, []string{"test"}, ctl, "call-int", EngineCargo)
	<-watching
	if !<-started {
		t.Fatalf("remote cargo never started; stderr:\n%s", errw.String())
	}
	if rc != 128+int(syscall.SIGTERM) {
		t.Fatalf("interrupted exit = %d, want %d; stderr:\n%s\nstdout:\n%s", rc, 128+int(syscall.SIGTERM), errw.String(), out.String())
	}
	if time.Since(t0) > 60*time.Second {
		t.Fatalf("took %v", time.Since(t0))
	}
	pids := startedCargoPIDs(t, f.base)
	if len(pids) != 1 {
		t.Fatalf("started pids = %v", pids)
	}
	guardWaitUntil(t, "the remote cargo to be reaped", func() bool { return !pidAlive(pids[0]) })
}
