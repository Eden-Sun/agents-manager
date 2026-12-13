//go:build unix

package fsbound

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"golang.org/x/sys/unix"
)

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func closeOK(t *testing.T, f *os.File) {
	t.Helper()
	if f != nil {
		f.Close()
	}
}

func TestOpenBoundDirWalksRealDirectoriesOnly(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	mustMkdirAll(t, filepath.Join(base, "a", "b"))
	mustWrite(t, filepath.Join(outside, "secret"), "x")
	mustSymlink(t, outside, filepath.Join(base, "a", "link"))
	mustWrite(t, filepath.Join(base, "a", "file"), "x")

	d, err := OpenBoundDir(base, []string{"a", "b"}, nil)
	if err != nil {
		t.Fatalf("real chain refused: %v", err)
	}
	closeOK(t, d)

	if d, err := OpenBoundDir(base, []string{"a", "link"}, nil); err == nil {
		closeOK(t, d)
		t.Fatal("symlinked component was followed")
	}
	if d, err := OpenBoundDir(base, []string{"a", "file"}, nil); err == nil {
		closeOK(t, d)
		t.Fatal("regular file opened as a directory")
	}
	for _, bad := range []string{"..", ".", "", "a/b", "a\x00"} {
		d, err := OpenBoundDir(base, []string{bad}, nil)
		closeOK(t, d)
		expectErr(t, err, errEntryName)
	}
}

func TestOpenBoundDirChecksTheOwnerOfEveryComponent(t *testing.T) {
	base := t.TempDir()
	mustMkdirAll(t, filepath.Join(base, "a"))
	me := uint32(os.Geteuid())
	d, err := OpenBoundDir(base, []string{"a"}, &me)
	if err != nil {
		t.Fatalf("own directory refused: %v", err)
	}
	closeOK(t, d)

	other := me + 1
	d, err = OpenBoundDir(base, []string{"a"}, &other)
	closeOK(t, d)
	expectErr(t, err, errOwnerMismatch)

	d, err = OpenBoundDir(base, nil, &other)
	if err != nil {
		t.Fatalf("the base itself is not owner checked: %v", err)
	}
	closeOK(t, d)
}

func TestOpenBoundFileOpensOnlySingleLinkRegularFiles(t *testing.T) {
	base := t.TempDir()
	mustMkdirAll(t, filepath.Join(base, "d"))
	mustWrite(t, filepath.Join(base, "d", "ok"), "hello")
	mustWrite(t, filepath.Join(base, "target"), "secret")
	mustSymlink(t, filepath.Join(base, "target"), filepath.Join(base, "d", "sym"))
	if err := os.Link(filepath.Join(base, "target"), filepath.Join(base, "d", "hard")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(base, "d", "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}

	f, err := OpenBoundFile(base, []string{"d", "ok"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(b) != "hello" {
		t.Fatalf("read = %q, %v", b, err)
	}

	cases := map[string]error{
		"sym":  errNotRegular,
		"hard": errHardLinked,
		"fifo": errNotRegular,
	}
	for name, want := range cases {
		f, err := OpenBoundFile(base, []string{"d", name}, nil)
		closeOK(t, f)
		if !errors.Is(err, want) {
			t.Fatalf("%s: err = %v; want %v", name, err, want)
		}
	}
	f, err = OpenBoundFile(base, []string{"d"}, nil)
	closeOK(t, f)
	expectErr(t, err, errNotRegular)

	f, err = OpenBoundFile(base, nil, nil)
	closeOK(t, f)
	expectErr(t, err, errEntryName)

	f, err = OpenBoundFile(base, []string{"d", "missing"}, nil)
	closeOK(t, f)
	if !IsNotExist(err) {
		t.Fatalf("missing file: err = %v; want not-exist", err)
	}
}

func TestOpenEntryLeavesTheDescriptorBlocking(t *testing.T) {
	base, root := editRoot(t)
	mustWrite(t, filepath.Join(base, "f"), "x")
	f, err := OpenEntry(root, "f")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&unix.O_NONBLOCK != 0 {
		t.Fatal("O_NONBLOCK left set on the returned file")
	}
}

func TestReadDirBoundReportsKindsWithoutFollowingLinksAndStopsEarly(t *testing.T) {
	base, root := editRoot(t)
	mustWrite(t, filepath.Join(base, "file"), "12345")
	mustMkdirAll(t, filepath.Join(base, "dir"))
	mustSymlink(t, filepath.Join(base, "dir"), filepath.Join(base, "link"))

	got := map[string]BoundEntry{}
	done, err := ReadDirBound(root, func(e BoundEntry) bool {
		got[e.Name] = e
		return true
	})
	if err != nil || !done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if len(got) != 3 {
		t.Fatalf("entries = %v", got)
	}
	if e := got["file"]; !e.IsFile || e.IsDir || e.Size != 5 || e.Modified.IsZero() || e.Changed.IsZero() {
		t.Fatalf("file entry = %+v", e)
	}
	if e := got["dir"]; e.IsFile || !e.IsDir {
		t.Fatalf("dir entry = %+v", e)
	}
	if e := got["link"]; e.IsFile || e.IsDir {
		t.Fatalf("symlink to a dir reported as %+v", e)
	}

	seen := 0
	done, err = ReadDirBound(root, func(BoundEntry) bool {
		seen++
		return false
	})
	if err != nil || done || seen != 1 {
		t.Fatalf("early stop: done=%v err=%v seen=%d", done, err, seen)
	}
}

func TestRemoveTreeInDeletesTheTreeButNotWhatItsLinksPointTo(t *testing.T) {
	base, root := editRoot(t)
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "keep"), "x")
	mustMkdirAll(t, filepath.Join(base, "tree", "sub", "deep"))
	mustWrite(t, filepath.Join(base, "tree", "a"), "x")
	mustWrite(t, filepath.Join(base, "tree", "sub", "deep", "b"), "x")
	mustSymlink(t, outside, filepath.Join(base, "tree", "sub", "out"))
	mustSymlink(t, outside, filepath.Join(base, "toplink"))
	mustWrite(t, filepath.Join(base, "plain"), "x")

	if err := RemoveTreeIn(root, "tree"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(base, "tree")); !os.IsNotExist(err) {
		t.Fatalf("tree still there: %v", err)
	}
	if err := RemoveTreeIn(root, "toplink"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTreeIn(root, "plain"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("link target was touched: %v", err)
	}
	left, _ := os.ReadDir(base)
	if len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if err := RemoveTreeIn(root, "missing"); !IsNotExist(err) {
		t.Fatalf("missing: err = %v", err)
	}
	expectErr(t, RemoveTreeIn(root, ".."), errEntryName)
}

func TestRemoveEmptyDirRefusesADirectorySwappedUnderneath(t *testing.T) {
	base, root := editRoot(t)
	child, err := MakeNewDir(root, "c", 0o700)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if err := os.Rename(filepath.Join(base, "c"), filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	mustMkdirAll(t, filepath.Join(base, "c"))
	if err := RemoveEmptyDir(root, "c", child); err == nil {
		t.Fatal("removed a directory that replaced the one held open")
	}
	if _, err := os.Stat(filepath.Join(base, "c")); err != nil {
		t.Fatalf("replacement removed: %v", err)
	}

	again, err := OpenDirEntry(root, "c")
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err := RemoveEmptyDir(root, "c", again); err != nil {
		t.Fatalf("matching directory not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "c")); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
}

func TestMakeNewDirIsExclusiveAndCreateDirEntryIsNot(t *testing.T) {
	_, root := editRoot(t)
	d, err := MakeNewDir(root, "x", 0o700)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	d, err = MakeNewDir(root, "x", 0o700)
	closeOK(t, d)
	if !errors.Is(err, unix.EEXIST) {
		t.Fatalf("second MakeNewDir: err = %v; want EEXIST", err)
	}
	d, err = CreateDirEntry(root, "x", 0o700)
	if err != nil {
		t.Fatalf("CreateDirEntry on existing dir: %v", err)
	}
	d.Close()
	d, err = MakeNewDir(root, "a/b", 0o700)
	closeOK(t, d)
	expectErr(t, err, errEntryName)
}

func TestCreateBoundDirsRefusesASymlinkedComponent(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	d, err := CreateBoundDirs(base, []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if fi, err := os.Stat(filepath.Join(base, "a", "b", "c")); err != nil || !fi.IsDir() {
		t.Fatalf("not created: %v", err)
	}
	d, err = CreateBoundDirs(base, []string{"a", "b", "c"})
	if err != nil {
		t.Fatalf("existing chain refused: %v", err)
	}
	d.Close()

	mustSymlink(t, outside, filepath.Join(base, "a", "esc"))
	d, err = CreateBoundDirs(base, []string{"a", "esc", "inner"})
	closeOK(t, d)
	if err == nil {
		t.Fatal("followed a symlinked component")
	}
	if _, err := os.Lstat(filepath.Join(outside, "inner")); !os.IsNotExist(err) {
		t.Fatalf("created through the link: %v", err)
	}
	d, err = CreateBoundDirs(base, []string{"a", ".."})
	closeOK(t, d)
	expectErr(t, err, errEntryName)
}

func TestCreatePrivateBoundDirsCreatesAMissingBaseOwnerOnly(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "x", "y")
	d, err := CreatePrivateBoundDirs(base, []string{"p", "q"})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	for _, p := range []string{"x", "x/y", "x/y/p", "x/y/p/q"} {
		fi, err := os.Stat(filepath.Join(root, p))
		if err != nil {
			t.Fatal(err)
		}
		if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s mode = %v", p, fi.Mode())
		}
	}
	got, _ := os.ReadDir(filepath.Join(root, "x", "y"))
	if len(got) != 1 || got[0].Name() != "p" {
		t.Fatalf("x/y holds %v", got)
	}
}

func TestCreatePrivateBoundDirsWithATrailingSlashCreatesTheBaseOnce(t *testing.T) {
	root := t.TempDir()
	d, err := CreatePrivateBoundDirs(filepath.Join(root, "new")+"/", []string{"p"})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if fi, err := os.Stat(filepath.Join(root, "new", "p")); err != nil || !fi.IsDir() {
		t.Fatalf("new/p not created: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "new", "new")); !os.IsNotExist(err) {
		t.Fatalf("base created twice as new/new: %v", err)
	}
}

func TestCreatePrivateBoundDirsResolvesALinkedAncestorAndRefusesAFile(t *testing.T) {
	root := t.TempDir()
	real := t.TempDir()
	mustSymlink(t, real, filepath.Join(root, "link"))
	d, err := CreatePrivateBoundDirs(filepath.Join(root, "link", "made"), nil)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if fi, err := os.Stat(filepath.Join(real, "made")); err != nil || !fi.IsDir() {
		t.Fatalf("not created under the link target: %v", err)
	}

	mustWrite(t, filepath.Join(root, "file"), "x")
	d, err = CreatePrivateBoundDirs(filepath.Join(root, "file", "sub"), nil)
	closeOK(t, d)
	if err == nil {
		t.Fatal("created a directory under a regular file")
	}
}

func TestCreateNewFileInIsExclusiveAndDoesNotFollowLinks(t *testing.T) {
	base, root := editRoot(t)
	outside := t.TempDir()
	f, err := CreateNewFileIn(root, "n", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	f, err = CreateNewFileIn(root, "n", 0o600)
	closeOK(t, f)
	if !errors.Is(err, unix.EEXIST) {
		t.Fatalf("second create: err = %v", err)
	}
	mustSymlink(t, filepath.Join(outside, "victim"), filepath.Join(base, "dangling"))
	f, err = CreateNewFileIn(root, "dangling", 0o600)
	closeOK(t, f)
	if err == nil {
		t.Fatal("created through a dangling symlink")
	}
	if _, err := os.Lstat(filepath.Join(outside, "victim")); !os.IsNotExist(err) {
		t.Fatalf("link target created: %v", err)
	}
}

func TestEntryHelpersInsideOneDirectory(t *testing.T) {
	base, root := editRoot(t)
	other, err := MakeNewDir(root, "other", 0o700)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	mustWrite(t, filepath.Join(base, "a"), "x")
	mustSymlink(t, "a", filepath.Join(base, "s"))
	mustSymlink(t, "nowhere", filepath.Join(base, "broken"))

	for name, want := range map[string]bool{"a": true, "s": true, "broken": true, "zzz": false} {
		got, err := EntryExistsIn(root, name)
		if err != nil || got != want {
			t.Fatalf("EntryExistsIn(%s) = %v, %v", name, got, err)
		}
	}
	if _, err := EntryExistsIn(root, "../a"); !errors.Is(err, errEntryName) {
		t.Fatalf("bad name: %v", err)
	}
	if !IsSymlinkIn(root, "s") || !IsSymlinkIn(root, "broken") || IsSymlinkIn(root, "a") || IsSymlinkIn(root, "zzz") {
		t.Fatal("IsSymlinkIn misreports")
	}

	if err := LinkIn(root, "a", "b"); err != nil {
		t.Fatal(err)
	}
	expectErr(t, LinkIn(root, "a", "x/y"), errEntryName)
	if err := RenameIn(root, "b", "c"); err != nil {
		t.Fatal(err)
	}
	if err := RenameBetween(root, "c", other, "d"); err != nil {
		t.Fatal(err)
	}
	expectErr(t, RenameBetween(root, "a", other, ".."), errEntryName)
	if err := UnlinkIn(other, "d"); err != nil {
		t.Fatal(err)
	}
	expectErr(t, UnlinkIn(root, ""), errEntryName)

	var names []string
	if _, err := ReadDirBound(root, func(e BoundEntry) bool {
		names = append(names, e.Name)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	if want := []string{"a", "broken", "other", "s"}; !slices.Equal(names, want) {
		t.Fatalf("names = %v; want %v", names, want)
	}
}

func TestRenameExclusiveInRefusesAnExistingName(t *testing.T) {
	base, root := editRoot(t)
	mustWrite(t, filepath.Join(base, "a"), "A")
	mustWrite(t, filepath.Join(base, "b"), "B")
	if err := RenameExclusiveIn(root, "a", "b"); err == nil {
		t.Fatal("replaced an existing name")
	}
	if b, _ := os.ReadFile(filepath.Join(base, "b")); string(b) != "B" {
		t.Fatalf("b = %q", b)
	}
	if err := RenameExclusiveIn(root, "a", "c"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(base, "c")); string(b) != "A" {
		t.Fatalf("c = %q", b)
	}
	expectErr(t, RenameExclusiveIn(root, ".", "d"), errEntryName)
}

func TestUIDOfMatchesTheCaller(t *testing.T) {
	_, root := editRoot(t)
	uid, err := UIDOf(root)
	if err != nil {
		t.Fatal(err)
	}
	if uid != uint32(os.Geteuid()) {
		t.Fatalf("uid = %d; want %d", uid, os.Geteuid())
	}
}
