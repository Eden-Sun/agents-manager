//go:build unix

package remotecargo

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func putKB(t *testing.T, path string, kb int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, kb*1024), 0o644); err != nil {
		t.Fatal(err)
	}
}

func cappedAdmission(maxSharedKB uint64, lowDiskPct uint64) admission {
	return admission{Max: 64, Jobs: 1, QueueWaitSecs: 30, Pool: 1, MaxSharedKB: maxSharedKB, LowDiskPct: lowDiskPct}
}

func fillTargetTree(t *testing.T, tree string) {
	t.Helper()
	for _, f := range []struct {
		path string
		kb   int
	}{
		{"debug/.fingerprint/f", 4},
		{"debug/deps/a", 100},
		{"debug/incremental/i", 300},
		{"release/.fingerprint/f", 4},
		{"x86_64-unknown-linux-gnu/debug/.fingerprint/f", 4},
		{"x86_64-unknown-linux-gnu/kx-fast/.fingerprint/f", 4},
		{"kx2197-exp/.fingerprint/f", 4},
		{"kx2197-exp/deps/a", 50},
		{"cargo-timings/t.html", 4},
	} {
		putKB(t, filepath.Join(tree, f.path), f.kb)
	}
}

func TestAnOversizedSharedTargetDropsIncrementalFirstThenTheWholeTarget(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	target := filepath.Join(base, "rc", guardTestHash, "shared", "target")
	putKB(t, filepath.Join(target, "debug/deps/a"), 300)
	putKB(t, filepath.Join(target, "debug/incremental/x/y"), 300)
	putKB(t, filepath.Join(target, "x86_64-unknown-linux-gnu/release/incremental/z"), 100)

	g := guardLeaseWith(t, base, guardTestHash, "job-1-1", cappedAdmission(500, 0))
	if !strings.HasSuffix(g.hs.Dir, "/shared") {
		t.Fatalf("dir = %s", g.hs.Dir)
	}
	if code, err := g.finish(); err != nil || code != 0 {
		t.Fatalf("finish: %d %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(target, "debug/deps/a")); err != nil {
		t.Fatal("removing incremental is enough, deps must stay")
	}
	for _, gone := range []string{"debug/incremental", "x86_64-unknown-linux-gnu/release/incremental"} {
		if _, err := os.Stat(filepath.Join(target, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s must be removed", gone)
		}
	}

	putKB(t, filepath.Join(target, "debug/deps/b"), 400)
	putKB(t, filepath.Join(target, "debug/incremental/x/y"), 100)
	g = guardLeaseWith(t, base, guardTestHash, "job-2-2", cappedAdmission(500, 0))
	if code, err := g.finish(); err != nil || code != 0 {
		t.Fatalf("finish: %d %v", code, err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("still over the limit after removing incremental: the whole target goes")
	}
	if _, err := os.Stat(filepath.Dir(target)); err != nil {
		t.Fatal("the shared directory itself (sources) stays")
	}

	putKB(t, filepath.Join(target, "debug/deps/a"), 300)
	putKB(t, filepath.Join(target, "debug/incremental/x/y"), 300)
	g = guardLeaseWith(t, base, guardTestHash, "job-3-3", cappedAdmission(0, 0))
	if code, err := g.finish(); err != nil || code != 0 {
		t.Fatalf("finish: %d %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(target, "debug/incremental/x/y")); err != nil {
		t.Fatal("a limit of 0 means no limit")
	}
}

func TestLowDiskTrimsEveryIdleSharedTargetButNeverALockedOne(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	hashDir := filepath.Join(base, "rc", guardTestHash)
	other := filepath.Join(base, "rc", "00000000000000cc")
	idle := filepath.Join(hashDir, "shared-3", "target")
	elsewhere := filepath.Join(other, "shared", "target")
	locked := filepath.Join(hashDir, "shared-2", "target")
	for _, tree := range []string{idle, elsewhere, locked} {
		fillTargetTree(t, tree)
	}

	g := guardLeaseWith(t, base, guardTestHash, "job-1-1", cappedAdmission(400, 0))
	if code, err := g.finish(); err != nil || code != 0 {
		t.Fatalf("finish: %d %v", code, err)
	}
	for _, p := range []string{"kx2197-exp", "debug/incremental"} {
		if _, err := os.Stat(filepath.Join(idle, p)); err != nil {
			t.Fatalf("not low on disk, another copy must not be touched: %s", p)
		}
	}

	locker := startFlockHolder(t, filepath.Join(hashDir, "shared-2.lock"))
	defer locker()

	g = guardLeaseWith(t, base, guardTestHash, "job-2-2", cappedAdmission(400, 101))
	if code, err := g.finish(); err != nil || code != 0 {
		t.Fatalf("finish: %d %v", code, err)
	}
	for _, tree := range []string{idle, elsewhere} {
		for _, gone := range []string{"kx2197-exp", "x86_64-unknown-linux-gnu/kx-fast"} {
			if _, err := os.Stat(filepath.Join(tree, gone)); !os.IsNotExist(err) {
				t.Fatalf("a custom profile must be cleared: %s %s", tree, gone)
			}
		}
		if _, err := os.Stat(filepath.Join(tree, "debug/incremental")); !os.IsNotExist(err) {
			t.Fatalf("over the limit: incremental must go: %s", tree)
		}
		for _, keep := range []string{"debug/deps/a", "release/.fingerprint/f", "x86_64-unknown-linux-gnu/debug/.fingerprint/f", "cargo-timings/t.html"} {
			if _, err := os.Stat(filepath.Join(tree, keep)); err != nil {
				t.Fatalf("standard profile must stay: %s %s", tree, keep)
			}
		}
	}
	for _, keep := range []string{"kx2197-exp/deps/a", "debug/incremental/i"} {
		if _, err := os.Stat(filepath.Join(locked, keep)); err != nil {
			t.Fatalf("a locked copy is never touched: %s", keep)
		}
	}
}

func startFlockHolder(t *testing.T, lock string) func() {
	t.Helper()
	p, err := osStarter{}.Start(command{Name: "flock", Args: []string{"-x", lock, "sh", "-c", "echo LOCKED; exec sleep 60"}})
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(p.Stdout()).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "LOCKED" {
		p.Kill()
		t.Fatalf("locker did not take %s: %q %v", lock, line, err)
	}
	return func() {
		p.Kill()
		_, _ = p.Wait()
	}
}
