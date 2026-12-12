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
	"testing"
	"time"
)

type leaseResult struct {
	l   *lease
	err error
}

func guardLeaseAsync(base, hash, job string, a admission) <-chan leaseResult {
	ch := make(chan leaseResult, 1)
	go func() {
		token := newLeaseToken()
		l, err := startLease(osStarter{}, guardCommand(base, hash, job, token, a), token, nil, io.Discard)
		ch <- leaseResult{l, err}
	}()
	return ch
}

func waitLease(t *testing.T, ch <-chan leaseResult, within time.Duration) *lease {
	t.Helper()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("lease: %v", r.err)
		}
		return r.l
	case <-time.After(within):
		t.Fatal("lease did not come back in time")
		return nil
	}
}

func hangUpWhileQueued(t *testing.T, base, hash string, a admission) {
	t.Helper()
	token := newLeaseToken()
	p, err := osStarter{}.Start(guardCommand(base, hash, "job-2-2", token, a))
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(p.Stdout())
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("guard ended before queueing: %v", err)
		}
		if strings.TrimSpace(line) == "Q" {
			break
		}
		if strings.HasPrefix(line, "ROOT") {
			t.Fatal("should queue, not get a directory")
		}
	}
	_ = p.Stdin().Close()
	go func() { _, _ = io.Copy(io.Discard, r) }()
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
		t.Fatalf("helper hung up, but the queued guard kept its place (%+v)", a)
	}
}

func lockFreeAt(path string) bool {
	return exec.Command("flock", "-n", path, "true").Run() == nil
}

func autoMaxConcurrent(ncpu, memKB uint64, jobs int) int {
	byCPU := ncpu * 3 / uint64(max(jobs, 1))
	var byMem uint64
	if memKB > autoReserveKB {
		byMem = (memKB - autoReserveKB) / autoPerJobKB
	}
	m := min(byCPU, byMem)
	if m < 1 {
		m = 1
	}
	return int(m)
}

func TestGuardDifferentWorktreesShareOneRemoteCap(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	adm := admission{Max: 2, Jobs: 1, QueueWaitSecs: 60, Pool: 1}
	a := guardLeaseWith(t, base, "00000000000000a1", "job-1-1", adm)
	b := guardLeaseWith(t, base, "00000000000000b2", "job-2-2", adm)
	got := []int{a.hs.Slot, b.hs.Slot}
	if !(got[0] == 1 && got[1] == 2 || got[0] == 2 && got[1] == 1) {
		t.Fatalf("slots = %v", got)
	}
	c := guardLeaseAsync(base, "00000000000000c3", "job-3-3", adm)
	select {
	case <-c:
		t.Fatal("the third worktree must queue while the cap is full")
	case <-time.After(500 * time.Millisecond):
	}
	freed := a.hs.Slot
	_, _ = a.finish()
	cl := waitLease(t, c, 60*time.Second)
	if cl.hs.Slot != freed {
		t.Fatalf("waiter got slot %d, want the freed %d", cl.hs.Slot, freed)
	}
	_, _ = cl.finish()
	_, _ = b.finish()
}

func TestGuardQueueThatNeverMovesGivesUpWithExit75(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	holder := guardLeaseWith(t, base, "00000000000000a1", "job-1-1", admission{Max: 1, Jobs: 1, QueueWaitSecs: 30, Pool: 1})
	token := newLeaseToken()
	started := time.Now()
	_, err := startLease(osStarter{}, guardCommand(base, guardTestHash, "job-2-2", token, admission{Max: 1, Jobs: 1, QueueWaitSecs: 2, Pool: 1}), token, nil, io.Discard)
	if _, ok := err.(queueFullError); !ok {
		t.Fatalf("err = %v (%T)", err, err)
	}
	if took := time.Since(started); took < 2*time.Second || took >= 60*time.Second {
		t.Fatalf("must wait the full queue_wait_secs before giving up, took %v", took)
	}
	if !lockFreeAt(filepath.Join(base, "rc", guardTestHash, "shared.lock")) {
		t.Fatal("giving up must release the shared lock")
	}
	_, _ = holder.finish()
}

func TestGuardQueuedGuardWhoseHelperWentAwayLeavesTheQueue(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	lock := filepath.Join(base, "rc", guardTestHash, "shared.lock")
	slotHolder := guardLeaseWith(t, base, "00000000000000a1", "job-1-1", admission{Max: 1, Jobs: 1, QueueWaitSecs: 30, Pool: 1})
	hangUpWhileQueued(t, base, guardTestHash, admission{Max: 1, Jobs: 1, QueueWaitSecs: 120, Pool: 1})
	if !lockFreeAt(lock) {
		t.Fatal("the shared lock must be released when the queued guard ends")
	}
	_, _ = slotHolder.finish()

	sharedHolder := guardLease(t, base, guardTestHash, "job-1-1")
	hangUpWhileQueued(t, base, guardTestHash, admission{Jobs: 1, SharedWaitSecs: 120, QueueWaitSecs: 30, Pool: 1})
	_, _ = sharedHolder.finish()
}

func TestGuardQueuedJobThatGivesUpLeavesNoLockFileBehind(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	holder := guardLeaseWith(t, base, guardTestHash, "job-1-1", admission{Max: 1, Jobs: 1, QueueWaitSecs: 30, Pool: 1})
	hangUpWhileQueued(t, base, guardTestHash, admission{Max: 1, Jobs: 1, QueueWaitSecs: 120, Pool: 1})
	lock := filepath.Join(base, "rc", guardTestHash, "job-2-2.lock")
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("a job that gave up left %s behind", lock)
	}
	_, _ = holder.finish()
}

func TestGuardAutomaticCapMatchesTheDocumentedFormula(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	out, err := exec.Command("getconf", "_NPROCESSORS_ONLN").Output()
	if err != nil {
		t.Fatal(err)
	}
	ncpu, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		t.Fatal(err)
	}
	var memKB uint64
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			fields := strings.Fields(v)
			memKB, _ = strconv.ParseUint(fields[0], 10, 64)
		}
	}
	for _, jobs := range []int{1, 3, 8} {
		g := guardLeaseWith(t, base, guardTestHash, "job-1-1", admission{Max: 0, Jobs: jobs, QueueWaitSecs: 30, Pool: 1})
		if want := autoMaxConcurrent(ncpu, memKB, jobs); g.hs.SlotMax != want {
			t.Fatalf("jobs=%d ncpu=%d mem_kb=%d: cap = %d, want %d", jobs, ncpu, memKB, g.hs.SlotMax, want)
		}
		_, _ = g.finish()
	}
}

func TestGuardBusySharedTargetIsWaitedForAndOnlyGivenUpAfterALimit(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	a := guardLease(t, base, guardTestHash, "job-1-1")
	adir := a.hs.Dir
	if !strings.HasSuffix(adir, "/shared") {
		t.Fatalf("dir = %s", adir)
	}
	waiter := guardLeaseAsync(base, guardTestHash, "job-2-2", admission{Max: 3, Jobs: 1, SharedWaitSecs: 30, QueueWaitSecs: 30, Pool: 1})
	time.Sleep(300 * time.Millisecond)
	_, _ = a.finish()
	b := waitLease(t, waiter, 30*time.Second)
	if b.hs.Dir != adir {
		t.Fatalf("waiter got %s, want the same shared dir", b.hs.Dir)
	}
	started := time.Now()
	c := guardLeaseWith(t, base, guardTestHash, "job-3-3", admission{Max: 3, Jobs: 1, SharedWaitSecs: 2, QueueWaitSecs: 30, Pool: 1})
	if !strings.HasSuffix(c.hs.Dir, "/"+guardTestHash+"/job-3-3") {
		t.Fatalf("after the limit the call must use its own dir: %s", c.hs.Dir)
	}
	if time.Since(started) < time.Second {
		t.Fatalf("must wait for the shared target first, took %v", time.Since(started))
	}
	if c.obs.Outcome != "isolated" || c.obs.SharedWaitSec == nil || *c.obs.SharedWaitSec < 1 || c.obs.SlotWaitSec == nil {
		t.Fatalf("observation = %+v", c.obs)
	}
	_, _ = c.finish()
	_, _ = b.finish()
}

func TestGuardPoolHandsOutASeededCopyInsteadOfAColdDir(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	pool := admission{Max: 3, Jobs: 1, QueueWaitSecs: 30, Pool: 0}
	a := guardLeaseWith(t, base, guardTestHash, "job-1-1", pool)
	adir := a.hs.Dir
	if !strings.HasSuffix(adir, "/shared") {
		t.Fatalf("dir = %s", adir)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(adir, "target", "debug", ".fingerprint", "p-1"), 0o755))
	must(os.MkdirAll(filepath.Join(adir, "target", "debug", "deps"), 0o755))
	must(os.WriteFile(filepath.Join(adir, "target", "debug", ".fingerprint", "p-1", "lib-p"), []byte("fp"), 0o644))
	must(os.WriteFile(filepath.Join(adir, "target", "debug", "deps", "libp.rlib"), []byte("old"), 0o644))
	must(os.WriteFile(filepath.Join(adir, "Cargo.toml"), []byte("[package]\n"), 0o644))
	must(os.WriteFile(adir+".source-manifest", []byte("m"), 0o644))

	b := guardLeaseWith(t, base, guardTestHash, "job-2-2", pool)
	bdir := b.hs.Dir
	if !strings.HasSuffix(bdir, "/"+guardTestHash+"/shared-2") {
		t.Fatalf("first copy is busy, the second must be handed out: %s", bdir)
	}
	read := func(p string) string {
		t.Helper()
		raw, err := os.ReadFile(p)
		must(err)
		return string(raw)
	}
	if got := read(filepath.Join(bdir, "target", "debug", "deps", "libp.rlib")); got != "old" {
		t.Fatalf("artifact copied = %q", got)
	}
	if got := read(filepath.Join(bdir, "target", "debug", ".fingerprint", "p-1", "lib-p")); got != "fp" {
		t.Fatalf("fingerprint copied = %q", got)
	}
	if _, err := os.Stat(filepath.Join(bdir, "Cargo.toml")); err != nil {
		t.Fatal("sources must be copied too")
	}
	if got := read(bdir + ".source-manifest"); got != "m" {
		t.Fatalf("manifest copied = %q", got)
	}
	if _, err := os.Stat(bdir + ".seed"); !os.IsNotExist(err) {
		t.Fatal("the .seed staging dir must be renamed away")
	}
	must(os.WriteFile(filepath.Join(bdir, "target", "own"), []byte("b"), 0o644))
	if code, err := b.finish(); err != nil || code != 0 {
		t.Fatalf("finish b: %d %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(bdir, "target", "own")); err != nil {
		t.Fatal("every pool copy is kept for the next call, not removed")
	}
	if code, err := a.finish(); err != nil || code != 0 {
		t.Fatalf("finish a: %d %v", code, err)
	}
	must(os.WriteFile(filepath.Join(adir, "target", "debug", "deps", "libp.rlib"), []byte("new"), 0o644))
	c := guardLeaseWith(t, base, guardTestHash, "job-3-3", pool)
	d := guardLeaseWith(t, base, guardTestHash, "job-4-4", pool)
	if c.hs.Dir != adir || d.hs.Dir != bdir {
		t.Fatalf("c=%s d=%s", c.hs.Dir, d.hs.Dir)
	}
	if got := read(filepath.Join(bdir, "target", "debug", "deps", "libp.rlib")); got != "old" {
		t.Fatalf("an existing copy must not be re-copied: %q", got)
	}
	_, _ = d.finish()
	_, _ = c.finish()
}

func TestGuardFullPoolHandsOutWhicheverCopyFreesUpFirst(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	pool := admission{Max: 2, Jobs: 1, QueueWaitSecs: 30, Pool: 0}
	a := guardLeaseWith(t, base, guardTestHash, "job-1-1", pool)
	b := guardLeaseWith(t, base, guardTestHash, "job-2-2", pool)
	if !strings.HasSuffix(b.hs.Dir, "/shared-2") {
		t.Fatalf("b = %s", b.hs.Dir)
	}
	bdir := b.hs.Dir
	waiter := guardLeaseAsync(base, guardTestHash, "job-3-3", admission{Max: 3, Jobs: 1, SharedWaitSecs: 30, QueueWaitSecs: 30, Pool: 2})
	time.Sleep(300 * time.Millisecond)
	_, _ = b.finish()
	c := waitLease(t, waiter, 30*time.Second)
	if c.hs.Dir != bdir {
		t.Fatalf("waiter got %s, want the copy that freed up first (%s)", c.hs.Dir, bdir)
	}
	_, _ = c.finish()
	_, _ = a.finish()
}

func TestGuardPoolCopiesAreSharedTargetsForGC(t *testing.T) {
	t.Parallel()
	root := "/r"
	if k, ok := leafOf(root, "/r/0123456789abcdef/shared-2"); !ok || k != leafShared {
		t.Fatalf("shared-2 = %v %v", k, ok)
	}
	if k, ok := leafOf(root, "/r/0123456789abcdef/shared-12"); !ok || k != leafShared {
		t.Fatalf("shared-12 = %v %v", k, ok)
	}
	if _, ok := leafOf(root, "/r/0123456789abcdef/shared-"); ok {
		t.Fatal("shared- without a number is not ours")
	}
	if _, ok := leafOf(root, "/r/0123456789abcdef/shared-2.seed"); ok {
		t.Fatal("the seed staging dir is not a leaf")
	}
	dir := func(leaf string, idle uint64) remoteDir {
		return remoteDir{Path: "/r/0123456789abcdef/" + leaf, IdleSecs: idle}
	}
	hs := handshake{
		Root: root,
		Dir:  "/r/0123456789abcdef/shared-3",
		Dirs: []remoteDir{dir("shared", orphanIdleSecs+5), dir("shared-2", orphanIdleSecs+10)},
	}
	policy := gcPolicy{SharedIdleSecs: 24 * 3600, MaxShared: 2}
	got := selectGC(hs, policy)
	if len(got) != 1 || got[0] != "/r/0123456789abcdef/shared-2" {
		t.Fatalf("selectGC = %v; with 3 copies and a cap of 2 the least recently used goes", got)
	}
}
