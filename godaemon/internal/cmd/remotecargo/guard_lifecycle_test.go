//go:build unix

package remotecargo

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const guardTestHash = "0123456789abcdef"

var guardQuick = admission{Max: 64, Jobs: 1, SharedWaitSecs: 0, QueueWaitSecs: 30, Pool: 1, MaxSharedKB: 0, LowDiskPct: 0}

func guardCommand(base, hash, job, token string, a admission) command {
	return command{Name: "sh", Args: []string{"-c", guardScript("rc", hash, job, token, a)}, Dir: base}
}

func guardLease(t *testing.T, base, hash, job string) *lease {
	t.Helper()
	return guardLeaseWith(t, base, hash, job, guardQuick)
}

func guardLeaseWith(t *testing.T, base, hash, job string, a admission) *lease {
	t.Helper()
	token := newLeaseToken()
	l, err := startLease(osStarter{}, guardCommand(base, hash, job, token, a), token, nil, io.Discard)
	if err != nil {
		t.Fatalf("guard should hand out a directory: %v", err)
	}
	return l
}

func guardFakeHome(t *testing.T, base string) string {
	t.Helper()
	home := filepath.Join(base, "home")
	bin := filepath.Join(home, ".cargo", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, filepath.Join(bin, "cargo"), "touch \"$PWD/../cargo-started-$$\"\nexec sleep 60\n")
	return home
}

func writeExecFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func guardSpawnRun(t *testing.T, base, home, dir, token string, extraEnv ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sh", "-c", cargoRunScript(dir, "", token, 1, 0, []string{"test"}))
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, extraEnv...)
	cmd.Dir = base
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func guardStarted(dir string) bool {
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "cargo-started-") {
			return true
		}
	}
	return false
}

func guardWaitUntil(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func guardWaitRun(t *testing.T, cmd *exec.Cmd) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(8 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		t.Fatal("the run went on to start cargo")
		return nil
	}
}

func TestGuardFinishedCallRemovesPrivateDirAndKeepsSharedTarget(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	a := guardLease(t, base, guardTestHash, "job-1-1")
	if !strings.HasSuffix(a.hs.Dir, "/"+guardTestHash+"/shared") {
		t.Fatalf("first call dir = %s", a.hs.Dir)
	}
	if err := os.MkdirAll(filepath.Join(a.hs.Dir, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.hs.Dir, "target", "marker"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := guardLease(t, base, guardTestHash, "job-2-2")
	if !strings.HasSuffix(b.hs.Dir, "/"+guardTestHash+"/job-2-2") {
		t.Fatalf("second call must fall back to its own dir while shared is held: %s", b.hs.Dir)
	}
	bdir := b.hs.Dir
	if _, err := os.Stat(bdir); err != nil {
		t.Fatal(err)
	}
	if code, err := b.finish(); err != nil || code != 0 {
		t.Fatalf("finish b: %d %v", code, err)
	}
	if _, err := os.Stat(bdir); !os.IsNotExist(err) {
		t.Fatal("job dir must be removed after finish")
	}
	if _, err := os.Stat(bdir + ".lock"); !os.IsNotExist(err) {
		t.Fatal("job lock must be removed after finish")
	}
	adir := a.hs.Dir
	if code, err := a.finish(); err != nil || code != 0 {
		t.Fatalf("finish a: %d %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(adir, "target", "marker")); err != nil {
		t.Fatal("shared target must be kept for the next call")
	}
	c := guardLease(t, base, guardTestHash, "job-3-3")
	if c.hs.Dir != adir {
		t.Fatalf("next call must reuse shared: %s != %s", c.hs.Dir, adir)
	}
	_, _ = c.finish()
}

func TestGuardInterruptedCallStopsTheRemoteCargoAndRemovesItsDir(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := guardFakeHome(t, base)
	holder := guardLease(t, base, guardTestHash, "job-1-1")
	lease := guardLease(t, base, guardTestHash, "job-2-2")
	dir, token := lease.hs.Dir, lease.hs.Token
	run := guardSpawnRun(t, base, home, dir, token)
	guardWaitUntil(t, "fake cargo to start", func() bool { return guardStarted(dir) })

	if code, err := lease.finish(); err != nil || code != 0 {
		t.Fatalf("finish: %d %v", code, err)
	}
	done := make(chan error, 1)
	go func() { done <- run.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("interrupted cargo must not exit successfully")
		}
	case <-time.After(15 * time.Second):
		_ = syscall.Kill(-run.Process.Pid, syscall.SIGKILL)
		t.Fatal("remote cargo still running after its lease ended")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("interrupt must also remove the dir")
	}
	_, _ = holder.finish()
}

func TestGuardLateRunAfterLeaseEndedDoesNotStartCargo(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := guardFakeHome(t, base)
	lease := guardLease(t, base, guardTestHash, "job-1-1")
	dir, token := lease.hs.Dir, lease.hs.Token
	_, _ = lease.finish()
	err := guardSpawnRun(t, base, home, dir, token).Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	if code != 126 {
		t.Fatalf("late run exit = %d, want 126", code)
	}
	if guardStarted(dir) {
		t.Fatal("late run must not start cargo")
	}
}

func TestGuardRunStartsInTheSameSubdirectoryAsTheLocalCall(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := guardFakeHome(t, base)
	writeExecFile(t, filepath.Join(home, ".cargo", "bin", "cargo"), "pwd > \"$AM_TEST_PWD\"\n")
	lease := guardLease(t, base, guardTestHash, "job-1-1")
	dir, token := lease.hs.Dir, lease.hs.Token
	if err := os.MkdirAll(filepath.Join(dir, "daemon", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"daemon/src", ""} {
		out := filepath.Join(base, "pwd.out")
		_ = os.Remove(out)
		cmd := exec.Command("sh", "-c", cargoRunScript(dir, sub, token, 1, 0, []string{"check"}))
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "AM_TEST_PWD=" + out}
		cmd.Dir = base
		if err := cmd.Run(); err != nil {
			t.Fatalf("sub=%q: %v", sub, err)
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := filepath.EvalSymlinks(filepath.Join(dir, sub))
		have, _ := filepath.EvalSymlinks(strings.TrimSpace(string(got)))
		if have != want {
			t.Fatalf("sub=%q: cwd = %s, want %s", sub, have, want)
		}
	}
	_, _ = lease.finish()
}

func TestGuardStaleRunIsRefusedAfterTheNextLeaseTakesOverTheSameDir(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := guardFakeHome(t, base)
	a := guardLease(t, base, guardTestHash, "job-1-1")
	dir, stale := a.hs.Dir, a.hs.Token
	_, _ = a.finish()
	b := guardLease(t, base, guardTestHash, "job-2-2")
	if b.hs.Dir != dir {
		t.Fatalf("b must take the same shared dir: %s", b.hs.Dir)
	}
	if b.hs.Token == stale {
		t.Fatal("every generation needs a fresh token")
	}
	err := guardWaitRun(t, guardSpawnRun(t, base, home, dir, stale))
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 126 {
		t.Fatalf("stale run = %v", err)
	}
	if guardStarted(dir) {
		t.Fatal("stale run must not run cargo in the next generation's dir")
	}
	run := guardSpawnRun(t, base, home, dir, b.hs.Token)
	guardWaitUntil(t, "the current lease's cargo to start", func() bool { return guardStarted(dir) })
	if code, err := b.finish(); err != nil || code != 0 {
		t.Fatalf("finish b: %d %v", code, err)
	}
	_ = guardWaitRun(t, run)
}

func TestGuardLeaseIdentityIsTheCallersTokenAndCleanupReapsOnlyItsGeneration(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := guardFakeHome(t, base)
	a := guardLease(t, base, guardTestHash, "job-1-1")
	dir, stale := a.hs.Dir, a.token
	if a.hs.Token != stale {
		t.Fatal("guard must hand the token back unchanged")
	}
	owner, _ := os.ReadFile(dir + ".owner")
	if strings.TrimSpace(string(owner)) != stale {
		t.Fatalf("owner = %q", owner)
	}
	if strconv.Itoa(a.proc.(*osProcess).cmd.Process.Pid) == stale {
		t.Fatal("identity must not be the guard shell's PID")
	}
	_, _ = a.finish()

	b := guardLease(t, base, guardTestHash, "job-2-2")
	owner, _ = os.ReadFile(dir + ".owner")
	if strings.TrimSpace(string(owner)) != b.hs.Token {
		t.Fatalf("owner after takeover = %q", owner)
	}
	decoy := exec.Command("sleep", "60")
	decoy.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = decoy.Process.Kill(); _ = decoy.Wait() }()
	if err := os.WriteFile(dir+".pgid-"+stale, []byte(strconv.Itoa(decoy.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := guardSpawnRun(t, base, home, dir, b.hs.Token)
	guardWaitUntil(t, "the current lease's cargo to start", func() bool { return guardStarted(dir) })
	if _, err := os.Stat(dir + ".pgid-" + b.hs.Token); err != nil {
		t.Fatal("sidecar must be named by the token")
	}
	if code, err := b.finish(); err != nil || code != 0 {
		t.Fatalf("finish b: %d %v", code, err)
	}
	_ = guardWaitRun(t, run)
	if err := decoy.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("another generation's sidecar must not reap its process")
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "*.pgid-*"))
	if len(leftovers) != 0 {
		t.Fatalf("sidecars must be cleaned: %v", leftovers)
	}
}

func TestGuardGCRemovesOrphansButNeverDirInUseOrOutsideLayout(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	rc := filepath.Join(base, "rc")
	h, h2 := "00000000000000aa", "00000000000000bb"
	for _, d := range []string{h + "/111", h + "/222", h + "/333", h + "/src", h2 + "/444", "nothex/555"} {
		if err := os.MkdirAll(filepath.Join(rc, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(base, "outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	busy := exec.Command("sleep", "60")
	busy.Dir = filepath.Join(rc, h, "222")
	if err := busy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Process.Kill(); _ = busy.Wait() }()
	locker := exec.Command("flock", filepath.Join(rc, h, "333.lock"), "sh", "-c", "echo LOCKED; exec sleep 60")
	stdout, err := locker.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := locker.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Process.Kill(); _ = locker.Wait() }()
	line, _ := bufio.NewReader(stdout).ReadString('\n')
	if strings.TrimSpace(line) != "LOCKED" {
		t.Fatalf("locker did not take the lock: %q", line)
	}

	g := guardLease(t, base, guardTestHash, "job-9-9")
	root := g.hs.Root
	find := func(leaf string) *remoteDir {
		for i := range g.hs.Dirs {
			if g.hs.Dirs[i].Path == root+"/"+leaf {
				return &g.hs.Dirs[i]
			}
		}
		return nil
	}
	orphan := find(h + "/111")
	if orphan == nil || orphan.Locked || orphan.Busy {
		t.Fatalf("orphan listing = %+v", orphan)
	}
	if d := find(h + "/222"); d == nil || !d.Busy {
		t.Fatalf("busy dir = %+v", d)
	}
	if d := find(h + "/333"); d == nil || !d.Locked {
		t.Fatalf("locked dir = %+v", d)
	}
	if find(h+"/src") != nil || find("nothex/555") != nil {
		t.Fatalf("foreign layout must not be listed: %+v", g.hs.Dirs)
	}
	if picked := selectGC(g.hs, defaultGCPolicy()); len(picked) != 0 {
		t.Fatalf("fresh dirs are under the idle threshold: %v", picked)
	}
	own := g.hs.Dir
	g.collect([]string{
		root + "/" + h + "/111",
		root + "/" + h + "/222",
		root + "/" + h + "/333",
		root + "/" + h + "/src",
		root + "/" + h2 + "/444",
		root + "/nothex/555",
		root + "/" + h + "/../" + h2,
		filepath.Join(base, "outside"),
		own,
	})
	if code, err := g.finish(); err != nil || code != 0 {
		t.Fatalf("finish: %d %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(rc, h, "111")); !os.IsNotExist(err) {
		t.Fatal("idle orphan must be removed")
	}
	if _, err := os.Stat(filepath.Join(rc, h2)); !os.IsNotExist(err) {
		t.Fatal("hash dir emptied by gc must go too")
	}
	for _, keep := range []string{h + "/222", h + "/333", h + "/src", "nothex/555"} {
		if _, err := os.Stat(filepath.Join(rc, keep)); err != nil {
			t.Fatalf("%s must be kept: %v", keep, err)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "outside")); err != nil {
		t.Fatal("outside the root must be kept")
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatal("own shared dir must not be collected by itself")
	}
}
