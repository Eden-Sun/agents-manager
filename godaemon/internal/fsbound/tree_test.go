//go:build unix

package fsbound

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func mustOpenDir(t *testing.T, p string) *os.File {
	t.Helper()
	d, err := OpenBoundDir(p, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestCreatePrivateBoundDirsRefusesIntermediateSwappedForSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "projects")); err != nil {
		t.Fatal(err)
	}
	if _, err := CreatePrivateBoundDirs(root, []string{"projects", "-cwd"}); err == nil {
		t.Fatal("followed a symlinked intermediate directory")
	}
	if _, err := os.Lstat(filepath.Join(outside, "-cwd")); !os.IsNotExist(err) {
		t.Fatalf("created a directory outside the bound root: %v", err)
	}
}

func TestCreatePrivateBoundDirsChildrenAre0700(t *testing.T) {
	root := t.TempDir()
	d, err := CreatePrivateBoundDirs(root, []string{"projects", "-cwd"})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	for _, p := range []string{filepath.Join(root, "projects"), filepath.Join(root, "projects", "-cwd")} {
		st, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode %o", p, st.Mode().Perm())
		}
	}
}

func TestCreateDirEntryOpensExistingButRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	dir := mustOpenDir(t, root)
	a, err := CreateDirEntry(dir, "a", 0o700)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	again, err := CreateDirEntry(dir, "a", 0o700)
	if err != nil {
		t.Fatalf("existing directory not reopened: %v", err)
	}
	again.Close()
	st, _ := os.Lstat(filepath.Join(root, "a"))
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateDirEntry(dir, "link", 0o700); err == nil {
		t.Fatal("opened a symlink as a directory")
	}
	if _, err := CreateDirEntry(dir, "../escaped", 0o700); err == nil {
		t.Fatal("accepted a path instead of an entry name")
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(root), "escaped")); !os.IsNotExist(err) {
		t.Fatalf("created a directory outside the bound directory: %v", err)
	}
}

func TestCreateNewFileInRefusesSymlinkTarget(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.Symlink(outside, filepath.Join(root, "f")); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateNewFileIn(mustOpenDir(t, root), "f", 0o600); err == nil {
		t.Fatal("created through a symlink")
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatal("symlink target was created")
	}
}

func TestOpenEntryRefusesSymlinkTarget(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "t.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenEntry(mustOpenDir(t, root), "t.jsonl"); err == nil {
		t.Fatal("followed a symlinked file")
	}
}

func TestRenameNoreplaceInRefusesExistingTarget(t *testing.T) {
	root := t.TempDir()
	dir := mustOpenDir(t, root)
	if err := os.WriteFile(filepath.Join(root, "tmp"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dst"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := RenameNoreplaceIn(dir, "tmp", "dst")
	if !errors.Is(err, unix.EEXIST) {
		t.Fatalf("want EEXIST, got %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "dst")); string(b) != "old" {
		t.Fatalf("target overwritten: %q", b)
	}
	if _, err := os.Lstat(filepath.Join(root, "tmp")); err != nil {
		t.Fatal("source vanished on refused rename")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "ln")); err != nil {
		t.Fatal(err)
	}
	if err := RenameNoreplaceIn(dir, "tmp", "ln"); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("symlink target replaced: %v", err)
	}
	if err := RenameNoreplaceIn(dir, "tmp", "fresh"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "fresh")); string(b) != "new" {
		t.Fatalf("got %q", b)
	}
	if err := os.Mkdir(filepath.Join(root, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RenameNoreplaceIn(dir, "fresh", "a/b"); err == nil {
		t.Fatal("accepted a path as a new name")
	}
	if _, err := os.Lstat(filepath.Join(root, "a", "b")); !os.IsNotExist(err) {
		t.Fatalf("moved the file into a subdirectory: %v", err)
	}
}

func TestRemoveTreeInDoesNotFollowSymlinksOutOfTheTree(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(root, "tree", "sub")
	if err := os.MkdirAll(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(keep, filepath.Join(root, "tree", "filelink")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTreeIn(mustOpenDir(t, root), "tree"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "tree")); !os.IsNotExist(err) {
		t.Fatal("tree not removed")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("file outside the tree was removed: %v", err)
	}
}

func TestRemoveTreeInOnSymlinkRemovesOnlyTheLink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "ln")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTreeIn(mustOpenDir(t, root), "ln"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "ln")); !os.IsNotExist(err) {
		t.Fatal("link not removed")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("symlink target contents removed")
	}
}
