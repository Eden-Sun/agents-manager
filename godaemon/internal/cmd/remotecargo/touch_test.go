//go:build unix

package remotecargo

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func setMtimeAt(t *testing.T, path string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func mtimeOf(t *testing.T, path string) time.Time {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.ModTime()
}

func fakeCargoMtimePaths(t *testing.T, dir string) (string, string) {
	t.Helper()
	fingerprint := filepath.Join(dir, "target/debug/.fingerprint/test-crate-hash/lib-test_crate.json")
	depInfo := filepath.Join(dir, "target/debug/deps/test_crate-hash.d")
	for p, body := range map[string]string{fingerprint: "fingerprint\n", depInfo: "dep-info\n"} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return fingerprint, depInfo
}

func touchEnv() execEnv {
	return execEnv{starter: osStarter{}, stderr: io.Discard}
}

func TestFileTouchMovesPastEqualAndFutureCargoMtimes(t *testing.T) {
	for _, offset := range []time.Duration{0, time.Hour} {
		f := newFakeRemote(t, 60, "exit 0\n")
		dir := filepath.Join(f.base, "rc", "shared")
		if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		changed := filepath.Join(dir, "src", "lib.rs")
		if err := os.WriteFile(changed, []byte("source\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		artifact := time.Now().Add(offset)
		setMtimeAt(t, changed, artifact)
		fingerprint, depInfo := fakeCargoMtimePaths(t, dir)
		setMtimeAt(t, fingerprint, artifact)
		setMtimeAt(t, depInfo, artifact)

		if err := touchRemoteFiles(touchEnv(), f.cfg, dir, []string{"src/lib.rs"}); err != nil {
			t.Fatalf("offset %v: file invalidation should move beyond the Cargo cache baseline: %v", offset, err)
		}
		if offset == 0 {
			if !mtimeOf(t, changed).After(mtimeOf(t, fingerprint)) || !mtimeOf(t, changed).After(mtimeOf(t, depInfo)) {
				t.Fatal("changed source must be newer than equal-dated Cargo artifacts")
			}
			continue
		}
		if _, err := os.Stat(fingerprint); !os.IsNotExist(err) {
			t.Fatal("future-dated Cargo fingerprints must be invalidated after a clock rollback")
		}
		if _, err := os.Stat(depInfo); !os.IsNotExist(err) {
			t.Fatal("future-dated dep-info must be invalidated after a clock rollback")
		}
	}
}

func TestWorkspaceTouchMovesPastEqualAndFutureCargoMtimes(t *testing.T) {
	for _, offset := range []time.Duration{0, time.Hour} {
		f := newFakeRemote(t, 60, "exit 0\n")
		dir := filepath.Join(f.base, "rc", "shared")
		if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		source := filepath.Join(dir, "src", "lib.rs")
		if err := os.WriteFile(source, []byte("source\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		artifact := time.Now().Add(offset)
		setMtimeAt(t, source, artifact)
		fingerprint, depInfo := fakeCargoMtimePaths(t, dir)
		setMtimeAt(t, fingerprint, artifact)
		setMtimeAt(t, depInfo, artifact)

		if err := touchRemoteWorkspace(touchEnv(), f.cfg, dir); err != nil {
			t.Fatalf("offset %v: workspace invalidation should move beyond the Cargo cache baseline: %v", offset, err)
		}
		if offset == 0 {
			if !mtimeOf(t, source).After(mtimeOf(t, fingerprint)) || !mtimeOf(t, source).After(mtimeOf(t, depInfo)) {
				t.Fatal("source must be newer than equal-dated Cargo artifacts")
			}
			continue
		}
		if _, err := os.Stat(fingerprint); !os.IsNotExist(err) {
			t.Fatal("future-dated Cargo fingerprints must be invalidated after a clock rollback")
		}
		if _, err := os.Stat(depInfo); !os.IsNotExist(err) {
			t.Fatal("future-dated dep-info must be invalidated after a clock rollback")
		}
	}
}

func TestCargoTargetSymlinksFailClosedForFileAndWorkspaceInvalidation(t *testing.T) {
	cases := []struct {
		name, linkPath, externalName, externalArtifact, visibleTrigger string
	}{
		{"target/debug", "target/debug", "external-debug", ".fingerprint/test-crate-hash/lib-test_crate.json", "target/release/deps/trigger.d"},
		{"target/debug/.fingerprint", "target/debug/.fingerprint", "external-fingerprint", "test-crate-hash/lib-test_crate.json", "target/debug/deps/test-crate-hash.d"},
		{"target/debug/deps", "target/debug/deps", "external-deps", "test_crate-hash.d", "target/debug/.fingerprint/test-crate-hash/lib-test_crate.json"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeRemote(t, 60, "exit 0\n")
			dir := filepath.Join(f.base, "rc", "shared")
			if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
				t.Fatal(err)
			}
			changed := filepath.Join(dir, "src", "lib.rs")
			if err := os.WriteFile(changed, []byte("source\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			setMtimeAt(t, changed, time.Unix(10, 0))
			fakeCargoMtimePaths(t, dir)

			link := filepath.Join(dir, c.linkPath)
			external := filepath.Join(f.base, c.externalName)
			if err := os.Rename(link, external); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(external, link); err != nil {
				t.Fatal(err)
			}
			future := time.Now().Add(time.Hour)
			externalArtifact := filepath.Join(external, c.externalArtifact)
			setMtimeAt(t, externalArtifact, future)
			trigger := filepath.Join(dir, c.visibleTrigger)
			if err := os.MkdirAll(filepath.Dir(trigger), 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(trigger); err != nil {
				if err := os.WriteFile(trigger, []byte("visible cache trigger\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			setMtimeAt(t, trigger, future)
			sourceBefore := mtimeOf(t, changed)
			externalBefore := mtimeOf(t, externalArtifact)

			if err := touchRemoteFiles(touchEnv(), f.cfg, dir, []string{"src/lib.rs"}); err != nil {
				t.Fatalf("a symlinked Cargo cache path must discard the shared target before touching sources: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "target")); !os.IsNotExist(err) {
				t.Fatalf("a symlink at %s must invalidate the complete local target tree", c.linkPath)
			}
			if !mtimeOf(t, changed).After(sourceBefore) {
				t.Fatal("changed source must move forward")
			}
			if !mtimeOf(t, externalArtifact).Equal(externalBefore) {
				t.Fatal("external cache artifacts must not be followed or touched")
			}
		})
	}

	f := newFakeRemote(t, 60, "exit 0\n")
	dir := filepath.Join(f.base, "rc", "shared")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "src", "lib.rs")
	if err := os.WriteFile(source, []byte("source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setMtimeAt(t, source, time.Unix(10, 0))
	_, depInfo := fakeCargoMtimePaths(t, dir)
	fingerprintDir := filepath.Join(dir, "target", "debug", ".fingerprint")
	external := filepath.Join(f.base, "external-workspace-fingerprint")
	if err := os.Rename(fingerprintDir, external); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, fingerprintDir); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	nested := filepath.Join(external, "test-crate-hash", "lib-test_crate.json")
	setMtimeAt(t, nested, future)
	setMtimeAt(t, depInfo, future)
	sourceBefore := mtimeOf(t, source)
	nestedBefore := mtimeOf(t, nested)

	if err := touchRemoteWorkspace(touchEnv(), f.cfg, dir); err != nil {
		t.Fatalf("workspace invalidation must discard a target tree with nested cache symlinks: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "target")); !os.IsNotExist(err) {
		t.Fatal("target must be discarded")
	}
	if !mtimeOf(t, source).After(sourceBefore) {
		t.Fatal("source must move forward")
	}
	if !mtimeOf(t, nested).Equal(nestedBefore) {
		t.Fatal("the external fingerprint behind a nested symlink must not be touched")
	}
	if _, err := os.Stat(depInfo); !os.IsNotExist(err) {
		t.Fatal("discarding the target must remove its local dep-info")
	}
}

func TestDirectoryAndExternalSymlinksForceWorkspaceInvalidation(t *testing.T) {
	t.Parallel()
	for _, targetIsDir := range []bool{false, true} {
		base := t.TempDir()
		root := filepath.Join(base, "source")
		target := filepath.Join(base, "outside-file")
		if targetIsDir {
			target = filepath.Join(base, "outside-dir")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(target, "input.txt"), []byte("included\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(target, []byte("included\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "src", "lib.rs"), []byte("old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, "include-link")); err != nil {
			t.Fatal(err)
		}
		before, err := scanSourceManifest(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "src", "lib.rs"), []byte("new\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		after, err := scanSourceManifest(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
			t.Fatalf("directory=%v: directory and workspace-external symlinks make changed-input scope unknown: %+v", targetIsDir, r)
		}
	}

	base := t.TempDir()
	root := filepath.Join(base, "source")
	for _, d := range []string{"assets", "src"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "assets", "value.txt"), []byte("old included input\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "lib.rs"), []byte("old source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("assets", filepath.Join(root, "assets-link")); err != nil {
		t.Fatal(err)
	}
	before, err := scanSourceManifest(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "assets", "value.txt"), []byte("new included input\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := scanSourceManifest(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
		t.Fatalf("content changes below an in-workspace directory symlink must invalidate the full workspace: %+v", r)
	}
}

func TestTheRemoteTouchSkipsALeftoverRootClaudeTree(t *testing.T) {
	f := newFakeRemote(t, 60, "exit 0\n")
	dir := filepath.Join(f.base, "shared")
	old := time.Unix(1_000_000, 0)
	stale := filepath.Join(dir, ".claude", "worktrees", "x", "target", "big")
	staleDist := filepath.Join(dir, "web", "dist", "index.html")
	live := filepath.Join(dir, "src", "lib.rs")
	for _, p := range []string{stale, staleDist, live} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		setMtimeAt(t, p, old)
	}
	if err := touchRemoteWorkspace(touchEnv(), f.cfg, dir); err != nil {
		t.Fatalf("touch succeeds: %v", err)
	}
	if !mtimeOf(t, stale).Equal(old) {
		t.Fatal("a leftover root .claude must not be touched")
	}
	if !mtimeOf(t, staleDist).After(old) {
		t.Fatal("workspace touch includes frontend build inputs")
	}
	if !mtimeOf(t, live).After(old) {
		t.Fatal("ordinary source is still touched")
	}
	setMtimeAt(t, live, old)
	setMtimeAt(t, staleDist, old)
	if err := touchRemoteFiles(touchEnv(), f.cfg, dir, []string{".claude/worktrees/x/target/big", "web/dist/index.html", "src/lib.rs"}); err != nil {
		t.Fatalf("file touch succeeds: %v", err)
	}
	if !mtimeOf(t, stale).Equal(old) {
		t.Fatal("the individual touch must skip the excluded root .claude tree")
	}
	if !mtimeOf(t, staleDist).After(old) {
		t.Fatal("individual touch includes frontend build inputs")
	}
	if !mtimeOf(t, live).After(old) {
		t.Fatal("the changed file must be touched")
	}
}
