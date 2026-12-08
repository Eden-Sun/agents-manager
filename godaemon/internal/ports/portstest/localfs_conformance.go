package portstest

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type LocalFSFixture struct {
	FS      ports.LocalFS
	Root    string
	Symlink func(target, link string) error
	Mkfifo  func(path string) error
	Mkdir   func(path string) error
}

func RunLocalFSConformance(t *testing.T, newFixture func(t *testing.T) LocalFSFixture) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("atomic writes are refused on windows until owner-only DACL and replace retry exist")
	}
	newCase := func(t *testing.T) (ports.LocalFS, string, func(string, string) error) {
		fx := newFixture(t)
		return fx.FS, fx.Root, fx.Symlink
	}
	ctx := context.Background()
	perms := true

	t.Run("AtomicWriteRoundTripsWithMode", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		p := filepath.Join(root, "a.txt")
		if err := fsys.WriteFileAtomic(ctx, p, []byte("one"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := fsys.ReadFile(ctx, p, 0)
		if err != nil || string(got) != "one" {
			t.Fatalf("read back = %q, %v", got, err)
		}
		if perms {
			info, err := fsys.Stat(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("mode = %o, want 600", info.Mode().Perm())
			}
		}
	})

	t.Run("AtomicWriteReplacesExistingContentAndMode", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		p := filepath.Join(root, "a.txt")
		if err := fsys.WriteFileAtomic(ctx, p, []byte("old-longer-content"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.WriteFileAtomic(ctx, p, []byte("new"), 0o640); err != nil {
			t.Fatal(err)
		}
		got, err := fsys.ReadFile(ctx, p, 0)
		if err != nil || string(got) != "new" {
			t.Fatalf("after overwrite = %q, %v", got, err)
		}
		if perms {
			info, _ := fsys.Stat(ctx, p)
			if info.Mode().Perm() != 0o640 {
				t.Fatalf("mode = %o, want 640", info.Mode().Perm())
			}
		}
	})

	t.Run("AtomicWriteLeavesNoTempFileBehind", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		if err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "x"), []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
		entries, err := fsys.ReadDir(ctx, root)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "x" {
			t.Fatalf("dir after atomic write = %v, want only x", names(entries))
		}
	})

	t.Run("AtomicWriteIntoMissingDirFailsNotExist", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "missing", "x"), []byte("v"), 0o600)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("err = %v, want ErrNotExist", err)
		}
	})

	t.Run("ReadThroughIntermediateSymlinkedDir", func(t *testing.T) {
		fxv := newFixture(t)
		fsys, root, link := fxv.FS, fxv.Root, fxv.Symlink
		real := filepath.Join(root, "realdir")
		if err := fxv.Mkdir(real); err != nil {
			t.Fatal(err)
		}
		if err := fsys.WriteFileAtomic(ctx, filepath.Join(real, "f"), []byte("inside"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := link("realdir", filepath.Join(root, "dirlink")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		got, err := fsys.ReadFile(ctx, filepath.Join(root, "dirlink", "f"), 0)
		if err != nil || string(got) != "inside" {
			t.Fatalf("read through dir link = %q, %v", got, err)
		}
		if err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "dirlink", "g"), []byte("via-link"), 0o600); err != nil {
			t.Fatalf("write through dir link: %v", err)
		}
		got, err = fsys.ReadFile(ctx, filepath.Join(real, "g"), 0)
		if err != nil || string(got) != "via-link" {
			t.Fatalf("write did not land in target dir: %q, %v", got, err)
		}
		ls, err := fsys.Lstat(ctx, filepath.Join(root, "dirlink"))
		if err != nil || ls.Mode()&fs.ModeSymlink == 0 {
			t.Fatalf("lstat of dir link = %v, %v", ls, err)
		}
	})

	t.Run("RenameOntoItselfKeepsTheFile", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		p := filepath.Join(root, "same")
		if err := fsys.WriteFileAtomic(ctx, p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.Rename(ctx, p, p); err != nil {
			t.Fatalf("self rename: %v", err)
		}
		got, err := fsys.ReadFile(ctx, p, 0)
		if err != nil || string(got) != "keep" {
			t.Fatalf("after self rename = %q, %v", got, err)
		}
	})

	t.Run("FIFOReadFailsWithoutBlocking", func(t *testing.T) {
		fx := newFixture(t)
		if fx.Mkfifo == nil {
			t.Skip("fixture has no fifo support")
		}
		p := filepath.Join(fx.Root, "pipe")
		if err := fx.Mkfifo(p); err != nil {
			t.Skipf("mkfifo unavailable: %v", err)
		}
		type result struct{ err error }
		done := make(chan result, 1)
		go func() {
			_, err := fx.FS.ReadFile(ctx, p, 0)
			done <- result{err}
		}()
		select {
		case r := <-done:
			if r.err == nil {
				t.Fatal("reading a fifo must fail, not succeed")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("ReadFile on a fifo blocked: must refuse non-regular files without opening them blocking")
		}
	})

	t.Run("ReadMissingFileIsNotExist", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		_, err := fsys.ReadFile(ctx, filepath.Join(root, "nope"), 0)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("err = %v, want ErrNotExist", err)
		}
	})

	t.Run("ReadDirectoryAsFileFails", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		if err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "f"), []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := fsys.ReadFile(ctx, root, 0); err == nil {
			t.Fatal("reading a directory as a file must fail")
		}
	})

	t.Run("ReadFileMaxBytesTruncates", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		p := filepath.Join(root, "big")
		if err := fsys.WriteFileAtomic(ctx, p, []byte("0123456789"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := fsys.ReadFile(ctx, p, 4)
		if err != nil || string(got) != "0123" {
			t.Fatalf("maxBytes=4 read = %q, %v", got, err)
		}
	})

	t.Run("ReadDirSortedWithKinds", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		if err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "b"), []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "a"), []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
		entries, err := fsys.ReadDir(ctx, root)
		if err != nil {
			t.Fatal(err)
		}
		if got := names(entries); len(got) != 2 || got[0] != "a" || got[1] != "b" {
			t.Fatalf("names = %v, want [a b]", got)
		}
		for _, e := range entries {
			if e.IsDir() {
				t.Fatalf("%s reported as dir", e.Name())
			}
		}
	})

	t.Run("ReadDirMissingIsNotExist", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		if _, err := fsys.ReadDir(ctx, filepath.Join(root, "gone")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("err = %v, want ErrNotExist", err)
		}
	})

	t.Run("StatFollowsAndLstatDoesNot", func(t *testing.T) {
		fsys, root, link := newCase(t)
		target := filepath.Join(root, "target")
		if err := fsys.WriteFileAtomic(ctx, target, []byte("12345"), 0o600); err != nil {
			t.Fatal(err)
		}
		ln := filepath.Join(root, "ln")
		if err := link("target", ln); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		st, err := fsys.Stat(ctx, ln)
		if err != nil || st.Size() != 5 || st.Mode().IsDir() {
			t.Fatalf("stat through link = %v, %v", st, err)
		}
		ls, err := fsys.Lstat(ctx, ln)
		if err != nil || ls.Mode()&fs.ModeSymlink == 0 {
			t.Fatalf("lstat of link = %v, %v", ls, err)
		}
		dest, err := fsys.Readlink(ctx, ln)
		if err != nil || dest != "target" {
			t.Fatalf("readlink = %q, %v", dest, err)
		}
		if _, err := fsys.Readlink(ctx, target); err == nil {
			t.Fatal("readlink on a regular file must fail")
		}
	})

	t.Run("RenameReplacesDestination", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		src := filepath.Join(root, "src")
		dst := filepath.Join(root, "dst")
		if err := fsys.WriteFileAtomic(ctx, src, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.WriteFileAtomic(ctx, dst, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.Rename(ctx, src, dst); err != nil {
			t.Fatal(err)
		}
		got, err := fsys.ReadFile(ctx, dst, 0)
		if err != nil || string(got) != "new" {
			t.Fatalf("dst = %q, %v", got, err)
		}
		if _, err := fsys.Stat(ctx, src); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("src still present: %v", err)
		}
	})

	t.Run("RenameMissingSourceIsNotExist", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		err := fsys.Rename(ctx, filepath.Join(root, "nope"), filepath.Join(root, "dst"))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("err = %v, want ErrNotExist", err)
		}
	})

	t.Run("ChmodChangesMode", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		p := filepath.Join(root, "c")
		if err := fsys.WriteFileAtomic(ctx, p, []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.Chmod(ctx, p, 0o644); err != nil {
			t.Fatal(err)
		}
		if perms {
			info, _ := fsys.Stat(ctx, p)
			if info.Mode().Perm() != 0o644 {
				t.Fatalf("mode = %o, want 644", info.Mode().Perm())
			}
		}
	})

	t.Run("RemoveDeletesAndMissingIsNotExist", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		p := filepath.Join(root, "r")
		if err := fsys.WriteFileAtomic(ctx, p, []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.Remove(ctx, p); err != nil {
			t.Fatal(err)
		}
		if err := fsys.Remove(ctx, p); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("second remove err = %v, want ErrNotExist", err)
		}
	})

	t.Run("CanceledContextFailsBeforeTouchingDisk", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		p := filepath.Join(root, "never")
		if err := fsys.WriteFileAtomic(cctx, p, []byte("v"), 0o600); !errors.Is(err, context.Canceled) {
			t.Fatalf("write err = %v, want context.Canceled", err)
		}
		if _, err := fsys.Stat(ctx, p); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("canceled write left a file: %v", err)
		}
	})
}

func names(entries []fs.DirEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}
