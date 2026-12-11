//go:build unix

package fsbound

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCreatePrivateBoundDirsCreatesMissingBaseAndPrivateChildren(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "a", "b")
	dir, err := CreatePrivateBoundDirs(base, []string{"projects", "-cwd"})
	if err != nil {
		t.Fatal(err)
	}
	dir.Close()
	for _, p := range []string{filepath.Join(root, "a"), base, filepath.Join(base, "projects"), filepath.Join(base, "projects", "-cwd")} {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", p, fi, err)
		}
	}
	again, err := CreatePrivateBoundDirs(base, []string{"projects", "-cwd"})
	if err != nil {
		t.Fatalf("existing dirs must reopen: %v", err)
	}
	again.Close()
}

func TestCreateBoundDirsDoesNotCreateMissingBase(t *testing.T) {
	if _, err := CreateBoundDirs(filepath.Join(t.TempDir(), "missing"), []string{"x"}); !IsNotExist(err) {
		t.Fatalf("want not exist, got %v", err)
	}
}

func TestCreateBoundDirsRefusesSymlinkComponent(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "projects")); err != nil {
		t.Fatal(err)
	}
	if _, err := CreatePrivateBoundDirs(root, []string{"projects", "x"}); err == nil {
		t.Fatal("symlinked component must be refused")
	}
	if _, err := os.Lstat(filepath.Join(outside, "x")); !os.IsNotExist(err) {
		t.Fatal("nothing may be created through the symlink")
	}
}

func TestCreateNewFileInIsExclusiveAndNoFollow(t *testing.T) {
	root := t.TempDir()
	dir, err := openDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	f, err := CreateNewFileIn(dir, "t.tmp", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, _ := os.Stat(filepath.Join(root, "t.tmp")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if _, err := CreateNewFileIn(dir, "t.tmp", 0o600); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("want EEXIST, got %v", err)
	}
	target := filepath.Join(t.TempDir(), "victim")
	if err := os.Symlink(target, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateNewFileIn(dir, "link", 0o600); err == nil {
		t.Fatal("must not create through a symlink")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("symlink target was created")
	}
	for _, bad := range []string{"", ".", "..", "a/b"} {
		if _, err := CreateNewFileIn(dir, bad, 0o600); !errors.Is(err, errEntryName) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestLinkInAndRenameInStayInDir(t *testing.T) {
	root := t.TempDir()
	dir, err := openDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := os.WriteFile(filepath.Join(root, "a"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LinkIn(dir, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := LinkIn(dir, "a", "b"); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("link onto existing: %v", err)
	}
	if err := UnlinkIn(dir, "a"); err != nil {
		t.Fatal(err)
	}
	if err := RenameIn(dir, "b", "c"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "c")); err != nil || string(b) != "x" {
		t.Fatalf("%q %v", b, err)
	}
	if err := RenameIn(dir, "c", "../escape"); !errors.Is(err, errEntryName) {
		t.Fatalf("escape: %v", err)
	}
	if err := LinkIn(dir, "c", "sub/x"); !errors.Is(err, errEntryName) {
		t.Fatalf("escape: %v", err)
	}
}

func TestRemoveTreeInRemovesNestedButNotSymlinkTargets(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(root, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "d1", "d2"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(tree, "f"), []byte("1"), 0o600)
	os.WriteFile(filepath.Join(tree, "d1", "d2", "g"), []byte("2"), 0o600)
	if err := os.Symlink(outside, filepath.Join(tree, "d1", "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "toplink")); err != nil {
		t.Fatal(err)
	}
	dir, err := openDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := RemoveTreeIn(dir, "tree"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTreeIn(dir, "toplink"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{tree, filepath.Join(root, "toplink")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s still there", p)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("symlink target content was removed")
	}
	if err := RemoveTreeIn(dir, "tree"); !IsNotExist(err) {
		t.Fatalf("missing: %v", err)
	}
}
