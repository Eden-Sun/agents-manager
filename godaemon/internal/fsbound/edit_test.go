//go:build unix

package fsbound

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func editRoot(t *testing.T) (string, *os.File) {
	t.Helper()
	dir := t.TempDir()
	root, err := OpenBoundDir(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return dir, root
}

func mustWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func expectErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("err = %v; want %v", err, want)
	}
}

func TestEditReadReturnsFileOrDirectoryButNothingElse(t *testing.T) {
	dir, root := editRoot(t)
	mustWrite(t, filepath.Join(dir, "f.txt"), "one\n")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := OpenEditTarget(root, []string{"f.txt"}, EditRead, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	d, err := OpenEditTarget(root, []string{"sub"}, EditRead, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	whole, err := OpenEditTarget(root, nil, EditRead, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	whole.Close()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = OpenEditTarget(root, []string{"pipe"}, EditRead, 1024)
	expectErr(t, err, ErrEditNotEditable)
}

func TestEditMissingPathIsUnresolvedAndSymlinksAreRefused(t *testing.T) {
	dir, root := editRoot(t)
	_, err := OpenEditTarget(root, []string{"ghost"}, EditRead, 1024)
	expectErr(t, err, ErrEditUnresolved)
	_, err = OpenEditTarget(root, []string{"ghost", "x"}, EditCreate, 1024)
	expectErr(t, err, ErrEditUnresolved)

	outside := filepath.Join(t.TempDir(), "secret")
	mustWrite(t, outside, "x")
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	_, err = OpenEditTarget(root, []string{"link"}, EditRead, 1024)
	expectErr(t, err, ErrEditRefused)
	_, err = OpenEditTarget(root, []string{"link"}, EditWrite, 1024)
	expectErr(t, err, ErrEditRefused)
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "dirlink")); err != nil {
		t.Fatal(err)
	}
	_, err = OpenEditTarget(root, []string{"dirlink", "x"}, EditCreate, 1024)
	expectErr(t, err, ErrEditRefused)
	got, _ := os.ReadFile(outside)
	if string(got) != "x" {
		t.Fatalf("symlink target was modified: %q", got)
	}
}

func TestEditCreateIsExclusiveAndOwnerOnly(t *testing.T) {
	dir, root := editRoot(t)
	f, err := OpenEditTarget(root, []string{"new.txt"}, EditCreate, 1024)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	st, err := os.Stat(filepath.Join(dir, "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("created mode = %v; want 0600", st.Mode().Perm())
	}
	_, err = OpenEditTarget(root, []string{"new.txt"}, EditCreate, 1024)
	expectErr(t, err, ErrEditRefused)
}

func TestEditWriteRequiresSingleLinkRegularFile(t *testing.T) {
	dir, root := editRoot(t)
	mustWrite(t, filepath.Join(dir, "f.txt"), "one")
	f, err := OpenEditTarget(root, []string{"f.txt"}, EditWrite, 1024)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Link(filepath.Join(dir, "f.txt"), filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	_, err = OpenEditTarget(root, []string{"f.txt"}, EditWrite, 1024)
	expectErr(t, err, ErrEditNotEditable)
	r, err := OpenEditTarget(root, []string{"f.txt"}, EditRead, 1024)
	if err != nil {
		t.Fatalf("hard-linked file must stay readable: %v", err)
	}
	r.Close()
	_, err = OpenEditTarget(root, []string{"sub"}, EditWrite, 1024)
	expectErr(t, err, ErrEditUnresolved)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = OpenEditTarget(root, []string{"sub"}, EditWrite, 1024)
	expectErr(t, err, ErrEditRefused)
}

func TestEditRejectsOversizedAndEmptyWriteTargets(t *testing.T) {
	dir, root := editRoot(t)
	mustWrite(t, filepath.Join(dir, "big"), strings.Repeat("x", 20))
	_, err := OpenEditTarget(root, []string{"big"}, EditRead, 10)
	expectErr(t, err, ErrEditTooLarge)
	_, err = OpenEditTarget(root, []string{"big"}, EditWrite, 10)
	expectErr(t, err, ErrEditTooLarge)
	_, err = OpenEditTarget(root, nil, EditWrite, 10)
	expectErr(t, err, ErrEditPathRequired)
	_, err = OpenEditTarget(root, nil, EditCreate, 10)
	expectErr(t, err, ErrEditPathRequired)
}

func TestEditWriteThroughFdSurvivesRenamingTheParent(t *testing.T) {
	dir, root := editRoot(t)
	if err := os.Mkdir(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "a", "f.txt"), "one")
	f, err := OpenEditTarget(root, []string{"a", "f.txt"}, EditWrite, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("ON"), 0); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(FdOf(f), &st); err != nil || st.Nlink != 1 {
		t.Fatalf("stat = %+v, %v", st, err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "a", "f.txt"))
	if string(got) != "ONe" {
		t.Fatalf("file = %q", got)
	}
}
