package remotecargo

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func busyWaiters(t *testing.T, err error) int {
	t.Helper()
	b, ok := isBusy(err)
	if !ok {
		t.Fatalf("want a busy answer, got %v", err)
	}
	return b.Waiters
}

func startQueuedGuard(t *testing.T, cmd command) process {
	t.Helper()
	p, err := osStarter{}.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	rd := bufio.NewReader(p.Stdout())
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("guard ended before queueing: %v", err)
		}
		if strings.HasPrefix(line, "ROOT") {
			t.Fatal("should queue, not get a directory")
		}
		if strings.TrimSpace(line) == "Q" {
			break
		}
	}
	go func() { _, _ = io.Copy(io.Discard, rd) }()
	return p
}

func releaseQueuedGuard(t *testing.T, p process) {
	t.Helper()
	_ = p.Stdin().Close()
	done := make(chan struct{})
	go func() {
		_, _ = p.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		p.Kill()
		<-done
		t.Fatal("queued guard kept waiting after its helper hung up")
	}
}

func unreachableSSH(t *testing.T, f fakeRemote) {
	t.Helper()
	writeExecFile(t, filepath.Join(f.base, "fakebin", "ssh"), "echo 'ssh: connect to host r7 port 22: No route to host' >&2\nexit 255\n")
}

func fakeHostEnv(dataDir string) hostEnv {
	return hostEnv{
		starter:  osStarter{},
		dataDir:  dataDir,
		stderr:   io.Discard,
		auth:     func(remoteCfg) (sshAuth, error) { return sshAuth{}, nil },
		describe: func(remoteCfg) string { return "fake" },
	}
}

func TestTrialGuardReportsBusyWithTheNumberOfWaiters(t *testing.T) {
	r, cwd, root := localGuardHost(t)
	h := hostEnv{starter: osStarter{}}
	_, held, err := acquire(h, []remoteCfg{r}, cwd, newDeadline(0))
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer func() { _, _ = held.finish() }()

	_, err = openLease(h, r, cwd, tryAdmission(r, ""), newDeadline(0))
	if got := busyWaiters(t, err); got != 0 {
		t.Fatalf("waiters = %d, want 0", got)
	}

	token := newLeaseToken()
	cmd, err := localShell(guardScript(root, cacheHash(osStarter{}, cwd), "job-3-3", token, h.admission(r)))
	if err != nil {
		t.Fatal(err)
	}
	waiter := startQueuedGuard(t, cmd)
	defer releaseQueuedGuard(t, waiter)

	_, err = openLease(h, r, cwd, tryAdmission(r, ""), newDeadline(0))
	if got := busyWaiters(t, err); got != 1 {
		t.Fatalf("waiters = %d, want 1", got)
	}
}

func TestTrialGuardCleansStaleUnlockedTmpTicketsButPreservesLockedOnes(t *testing.T) {
	r, cwd, root := localGuardHost(t)
	h := hostEnv{starter: osStarter{}}
	_, held, err := acquire(h, []remoteCfg{r}, cwd, newDeadline(0))
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer func() { _, _ = held.finish() }()

	qdir := filepath.Join(root, ".queue")
	if err := os.MkdirAll(qdir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Minute)
	stale := filepath.Join(qdir, "stale.tmp.111")
	lockedStale := filepath.Join(qdir, "stale.tmp.222")
	fresh := filepath.Join(qdir, "fresh.tmp.333")
	for _, p := range []string{stale, lockedStale} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(fresh, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	locker, err := osStarter{}.Start(command{Name: "flock", Args: []string{"-x", lockedStale, "sh", "-c", "echo LOCKED; exec sleep 60"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		locker.Kill()
		_, _ = locker.Wait()
	}()
	line, err := bufio.NewReader(locker.Stdout()).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "LOCKED" {
		t.Fatalf("locker did not take the lock: %q %v", line, err)
	}

	_, err = openLease(h, r, cwd, tryAdmission(r, ""), newDeadline(0))
	if got := busyWaiters(t, err); got != 0 {
		t.Fatalf("waiters = %d, want 0", got)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("an unlocked old tmp ticket must be cleaned up")
	}
	if _, err := os.Stat(lockedStale); err != nil {
		t.Fatal("an old tmp ticket that is still locked must survive")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a fresh tmp ticket must survive")
	}
}

func TestWithSeveralHostsABusyFirstHostHandsTheCallToAFreeSecond(t *testing.T) {
	a, cwd, _ := localGuardHost(t)
	h := hostEnv{starter: osStarter{}}
	_, held, err := acquire(h, []remoteCfg{a}, cwd, newDeadline(0))
	if err != nil {
		t.Fatalf("hold first host: %v", err)
	}
	defer func() { _, _ = held.finish() }()
	b := a
	b.RemoteRoot = filepath.Join(t.TempDir(), "rc-b")
	i, l, err := acquire(h, []remoteCfg{a, b}, cwd, newDeadline(0))
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer func() { _, _ = l.finish() }()
	if i != 1 {
		t.Fatalf("index = %d, want the free second host", i)
	}
	if !strings.HasPrefix(l.hs.Dir, b.RemoteRoot+"/") {
		t.Fatalf("dir %s is not under the second host's root", l.hs.Dir)
	}
}

func TestAnOverloadedLocalHostHasNoFreeSlotOnTrial(t *testing.T) {
	r, cwd, _ := localGuardHost(t)
	h := hostEnv{starter: osStarter{}}
	file := filepath.Join(t.TempDir(), "loadavg")
	old := defaultLoadavg
	defaultLoadavg = file
	t.Cleanup(func() { defaultLoadavg = old })

	if err := os.WriteFile(file, []byte("999.00 999.00 999.00 1/1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := openLease(h, r, cwd, tryAdmission(r, ""), newDeadline(0))
	if _, ok := isBusy(err); !ok {
		t.Fatalf("an overloaded host must answer busy, got %v", err)
	}
	if err := os.WriteFile(file, []byte("0.10 0.10 0.10 1/1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := openLease(h, r, cwd, tryAdmission(r, ""), newDeadline(0))
	if err != nil {
		t.Fatalf("a quiet host must hand out its slot: %v", err)
	}
	_, _ = l.finish()
}

func TestAnUnreachableFirstHostHandsTheCallToTheNextOne(t *testing.T) {
	local, cwd, _ := localGuardHost(t)
	f := newFakeRemote(t, 60, "exit 0\n")
	unreachableSSH(t, f)
	dataDir := t.TempDir()
	r7 := remoteCfg{Host: "r7", User: "r7", SSHPort: 22, RemoteRoot: filepath.Join(t.TempDir(), "rc-r7"), MaxConcurrent: 1, CargoJobs: 2, TimeoutSecs: 60}
	h := fakeHostEnv(dataDir)
	i, l, err := acquire(h, []remoteCfg{r7, local}, cwd, newDeadline(0))
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer func() { _, _ = l.finish() }()
	if i != 1 {
		t.Fatalf("index = %d, want the local second host", i)
	}
	if got, ok := readHealth(dataDir, r7.targetLabel()); !ok || got.Reachable {
		t.Fatalf("r7 must be recorded as unreachable: %+v %v", got, ok)
	}
}

func TestAQueueFullFallbackMarksTheQueuedHostNotTheFirstOne(t *testing.T) {
	local, cwd, _ := localGuardHost(t)
	f := newFakeRemote(t, 60, "exit 0\n")
	unreachableSSH(t, f)
	dataDir := t.TempDir()
	r7 := remoteCfg{Host: "r7", User: "r7", SSHPort: 22, RemoteRoot: filepath.Join(t.TempDir(), "rc-r7"), MaxConcurrent: 1, CargoJobs: 2, TimeoutSecs: 60}
	h := fakeHostEnv(dataDir)
	_, held, err := acquire(h, []remoteCfg{local}, cwd, newDeadline(0))
	if err != nil {
		t.Fatalf("hold local: %v", err)
	}
	defer func() { _, _ = held.finish() }()

	hq := h
	hq.waits = &waitLimits{shared: 0, queue: 1}
	_, _, err = acquire(hq, []remoteCfg{r7, local}, cwd, newDeadline(0))
	var qf queueFullError
	if !errors.As(err, &qf) {
		t.Fatalf("want queue full, got %v", err)
	}
	if qf.Host != local.Host {
		t.Fatalf("queue full names host %q, want the queued one %q", qf.Host, local.Host)
	}
	if got, ok := readHealth(dataDir, r7.targetLabel()); !ok || got.Reachable {
		t.Fatalf("r7 is still unreachable: %+v %v", got, ok)
	}
	if got, ok := readHealth(dataDir, local.targetLabel()); !ok || !got.Reachable {
		t.Fatalf("the queued local host answered, so it is reachable: %+v %v", got, ok)
	}
}

func TestATrialOnAFullHostDoesNotSeedANewPoolCopyFirst(t *testing.T) {
	base := t.TempDir()
	adm := admission{Max: 1, Jobs: 1, SharedWaitSecs: 0, QueueWaitSecs: 30, Pool: 2}
	held := guardLeaseWith(t, base, guardTestHash, "job-1-1", adm)
	if !strings.HasSuffix(held.hs.Dir, "/shared") {
		t.Fatalf("dir = %s", held.hs.Dir)
	}
	deps := filepath.Join(held.hs.Dir, "target", "debug", "deps")
	if err := os.MkdirAll(deps, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deps, "big"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	trial := admission{Max: 1, Jobs: 1, SharedWaitSecs: 0, QueueWaitSecs: 0, Pool: 2, Try: true}
	token := newLeaseToken()
	_, err := startLease(osStarter{}, guardCommand(base, guardTestHash, "job-2-2", token, trial), token, nil, io.Discard)
	if _, ok := isBusy(err); !ok {
		t.Fatalf("a full host must answer busy, got %v", err)
	}
	for _, p := range []string{"shared-2", "shared-2.seed"} {
		if _, statErr := os.Stat(filepath.Join(base, "rc", guardTestHash, p)); !os.IsNotExist(statErr) {
			t.Fatalf("%s must not be seeded before a slot is known", p)
		}
	}
	_, _ = held.finish()
}

func TestATrialWhoseLockFileWasRecycledReportsBusy(t *testing.T) {
	base := t.TempDir()
	realStat, err := exec.LookPath("stat")
	if err != nil {
		t.Skip("stat is not installed")
	}
	bin := filepath.Join(t.TempDir(), "statbin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, filepath.Join(bin, "stat"), "for a; do last=$a; done\ncase \"$*\" in *%d:%i*) case \"$last\" in /proc/*) ;; *.lock) echo 0:0; exit 0 ;; esac ;; esac\nexec "+shQuote(realStat)+" \"$@\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	trial := admission{Max: 2, Jobs: 1, SharedWaitSecs: 0, QueueWaitSecs: 0, Pool: 0, Try: true}
	token := newLeaseToken()
	_, err = startLease(osStarter{}, guardCommand(base, guardTestHash, "job-1-1", token, trial), token, nil, io.Discard)
	if _, ok := isBusy(err); !ok {
		t.Fatalf("a recycled lock file must count as busy for a trial, got %v", err)
	}
}
