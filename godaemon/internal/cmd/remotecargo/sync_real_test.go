//go:build unix

package remotecargo

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func realSyncFixture(t *testing.T) (fakeRemote, string, string) {
	t.Helper()
	f := newFakeRemote(t, 60, "exit 0\n")
	f.useRealRsync(t)
	dir := filepath.Join(f.base, "rc", cacheHash(osStarter{}, f.cwd), "shared")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return f, dir, f.cwd
}

func (f fakeRemote) useRealRsync(t *testing.T) {
	t.Helper()
	shim := filepath.Join(f.base, "fakebin", "rsync")
	var dirs []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d != filepath.Dir(shim) {
			dirs = append(dirs, d)
		}
	}
	real, err := lookPathIn(dirs, "rsync")
	if err != nil {
		t.Skip("rsync is not installed")
	}
	script := "n=$#\ni=0\nwhile [ $i -lt $n ]; do\n  a=$1; shift; i=$((i+1))\n  if [ \"$a\" = -e ]; then shift; i=$((i+1)); continue; fi\n  if [ $i -eq $n ]; then a=${a#*:}; fi\n  set -- \"$@\" \"$a\"\ndone\nexec " + shQuote(real) + " \"$@\"\n"
	if err := os.Remove(shim); err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, shim, script)
}

func lookPathIn(dirs []string, name string) (string, error) {
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

func (f fakeRemote) syncOnce(t *testing.T, cwd, dir string) error {
	t.Helper()
	return syncSource(execEnv{starter: osStarter{}, auth: sshAuth{}, rsync: "rsync", stderr: io.Discard}, f.cfg, cwd, dir)
}

func TestUnchangedSyncRefusesLeaseAndTargetSymlinksBeforeRsync(t *testing.T) {
	f, dir, cwd := realSyncFixture(t)
	if err := os.WriteFile(filepath.Join(cwd, "src", "lib.rs"), []byte("old source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(f.base, "outside-cache")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("must survive\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "target")); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err == nil {
		t.Fatal("even unchanged inputs must refuse a target symlink")
	}
	if err := os.Remove(filepath.Join(dir, "target")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "target", "debug")); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("an unchanged run may safely discard a cache containing symlinks: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "target")); !os.IsNotExist(err) {
		t.Fatal("the target tree with symlinks must be discarded")
	}
	if got, _ := os.ReadFile(filepath.Join(outside, "keep")); string(got) != "must survive\n" {
		t.Fatalf("outside cache was touched: %q", got)
	}

	outsideLease := filepath.Join(f.base, "outside-lease")
	if err := os.Rename(dir, outsideLease); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideLease, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "src", "lib.rs"), []byte("new source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err == nil {
		t.Fatal("a lease symlink must fail before rsync can follow it")
	}
	if got, _ := os.ReadFile(filepath.Join(outsideLease, "src", "lib.rs")); string(got) != "old source\n" {
		t.Fatalf("rsync followed the lease symlink: %q", got)
	}
}

func TestCorruptSourceManifestFallsBackToWorkspaceTouch(t *testing.T) {
	f, dir, cwd := realSyncFixture(t)
	if err := os.WriteFile(filepath.Join(cwd, "unrelated.txt"), []byte("same\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	unrelated := filepath.Join(dir, "unrelated.txt")
	setMtimeAt(t, unrelated, time.Unix(10, 0))
	before := mtimeOf(t, unrelated)
	if err := os.WriteFile(remoteManifestPath(dir), []byte("corrupt manifest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("a corrupt manifest should recover by syncing and full invalidation: %v", err)
	}
	if !mtimeOf(t, unrelated).After(before) {
		t.Fatal("a corrupt baseline must full-touch the remote workspace")
	}
}

func TestWorkspaceInvalidationIgnoresRemovedPathsAndPrunesTarget(t *testing.T) {
	f, dir, cwd := realSyncFixture(t)
	for _, p := range []string{"removed/child/input.txt", "switched/child/input.txt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(cwd, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, p), []byte("old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("initial tree sync: %v", err)
	}
	target := filepath.Join(dir, "target", "debug", "sentinel")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("keep target\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setMtimeAt(t, target, time.Unix(10, 0))
	targetBefore := mtimeOf(t, target)

	if err := os.RemoveAll(filepath.Join(cwd, "removed")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(cwd, "switched")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "switched"), []byte("now a regular file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("deletion and directory-to-file transition should synchronize: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "removed")); !os.IsNotExist(err) {
		t.Fatal("deleted paths must not be recreated by invalidation")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "switched")); string(got) != "now a regular file\n" {
		t.Fatalf("switched = %q", got)
	}
	if !mtimeOf(t, target).Equal(targetBefore) {
		t.Fatal("workspace invalidation must leave target artifacts alone")
	}
}

func TestSourceManifestHandlesNewlineNamesWithoutForgingTouchPaths(t *testing.T) {
	f, dir, cwd := realSyncFixture(t)
	name := "line\n[900] .f...p..... victim"
	source := filepath.Join(cwd, name)
	if err := os.WriteFile(source, []byte("script\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("first source manifest should synchronize: %v", err)
	}
	remoteSource := filepath.Join(dir, name)
	setMtimeAt(t, source, time.Unix(10, 0))
	setMtimeAt(t, remoteSource, time.Unix(10, 0))
	before := mtimeOf(t, remoteSource)
	if err := os.Chmod(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("newline path metadata change should synchronize: %v", err)
	}
	if !mtimeOf(t, remoteSource).After(before) {
		t.Fatal("the exact newline-containing path must be invalidated")
	}
	for _, forged := range []string{"line", "victim"} {
		if _, err := os.Stat(filepath.Join(dir, forged)); !os.IsNotExist(err) {
			t.Fatalf("filename bytes must not forge a second path to touch: %s", forged)
		}
	}
	manifest, err := readRemoteManifest(execEnv{starter: osStarter{}, stderr: io.Discard}, f.cfg, dir)
	if err != nil || manifest == nil {
		t.Fatalf("manifest = %v, %v", manifest, err)
	}
	if _, ok := manifest.Entries[name]; !ok {
		t.Fatal("manifest must record the exact newline-containing name")
	}
}

func TestRemoteCargoExclusionsAreOptInAndPruneOldRemoteInputs(t *testing.T) {
	f, dir, cwd := realSyncFixture(t)
	if err := os.WriteFile(filepath.Join(cwd, "Cargo.toml"), []byte("[workspace]\n[workspace.metadata.agents-manager.remote-cargo]\nexclude = [\"/web/node_modules\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cwd, "web", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "web", "node_modules", "package.json"), []byte("current\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "web", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "web", "node_modules", "stale.json"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("explicit node_modules exclusion should sync: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "web", "node_modules")); !os.IsNotExist(err) {
		t.Fatal("excluded paths must not leave old remote inputs behind")
	}
	if err := os.WriteFile(filepath.Join(cwd, "Cargo.toml"), []byte("[workspace]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.syncOnce(t, cwd, dir); err != nil {
		t.Fatalf("default policy should sync: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "web", "node_modules", "package.json")); string(got) != "current\n" {
		t.Fatalf("default policy must keep node_modules as an input: %q", got)
	}
}
