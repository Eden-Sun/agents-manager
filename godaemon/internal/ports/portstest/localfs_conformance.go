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
	Link    func(oldPath, newPath string) error
}

func RunLocalFSConformance(t *testing.T, newFixture func(t *testing.T) LocalFSFixture) {
	t.Helper()

	newCase := func(t *testing.T) (ports.LocalFS, string, func(string, string) error) {
		fx := newFixture(t)
		return fx.FS, fx.Root, fx.Symlink
	}
	ctx := context.Background()
	perms := runtime.GOOS != "windows"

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

	t.Run("OpenRegularReadsRangesAndIdentity", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		p := filepath.Join(root, "r.jsonl")
		if err := fsys.WriteFileAtomic(ctx, p, []byte("0123456789"), 0o600); err != nil {
			t.Fatal(err)
		}
		h, err := fsys.OpenRegular(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		for _, c := range []struct {
			off  int64
			n    int
			want string
		}{{2, 3, "234"}, {8, 10, "89"}, {10, 4, ""}, {99, 4, ""}, {0, 0, ""}} {
			got, err := h.ReadAt(ctx, c.off, c.n)
			if err != nil || string(got) != c.want {
				t.Fatalf("ReadAt(%d,%d) = %q, %v", c.off, c.n, got, err)
			}
		}
		opened, err := h.Stat(ctx)
		if err != nil {
			t.Fatal(err)
		}
		named, err := fsys.StatIdentity(ctx, p)
		if err != nil || opened != named || opened.Len != 10 || !opened.Instance.Known {
			t.Fatalf("fstat %+v, stat %+v, %v", opened, named, err)
		}
		if err := fsys.WriteFileAtomic(ctx, p, []byte("replaced"), 0o600); err != nil {
			t.Fatal(err)
		}
		still, err := h.Stat(ctx)
		if err != nil || still.Instance != opened.Instance {
			t.Fatalf("handle moved to another file: %+v, %v", still, err)
		}
		after, err := fsys.StatIdentity(ctx, p)
		if err != nil || after.Instance == opened.Instance {
			t.Fatalf("replaced path kept its identity: %+v, %v", after, err)
		}
		if got, err := h.ReadAt(ctx, 0, 3); err != nil || string(got) != "012" {
			t.Fatalf("old handle read = %q, %v", got, err)
		}
	})

	t.Run("OpenRegularRefusesEverythingButASingleLinkRegularFile", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("transcript open is not ported to windows yet")
		}
		fx := newFixture(t)
		at := func(parts ...string) string { return filepath.Join(append([]string{fx.Root}, parts...)...) }
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, d := range [][]string{{"acct"}, {"acct", "sessions"}, {"acct", "sessions", "d"}, {"other"}, {"other", "sessions"}, {"evil"}} {
			must(fx.Mkdir(at(d...)))
		}
		must(fx.FS.WriteFileAtomic(ctx, at("acct", "sessions", "d", "ok.jsonl"), []byte("x"), 0o600))
		must(fx.FS.WriteFileAtomic(ctx, at("other", "sessions", "secret.jsonl"), []byte("s"), 0o600))
		must(fx.Symlink(at("other", "sessions", "secret.jsonl"), at("final-link")))
		must(fx.Symlink(at("other", "sessions", "secret.jsonl"), at("acct", "sessions", "d", "link.jsonl")))
		must(fx.Symlink(at("other", "sessions"), at("acct", "sessions", "hop")))
		must(fx.Symlink(at("other", "sessions"), at("evil", "sessions")))
		must(fx.Mkfifo(at("pipe")))
		must(fx.Symlink(at("acct"), at("linked-home")))
		follow := func(p, want string) {
			t.Helper()
			h, err := fx.FS.OpenFollow(ctx, p)
			must(err)
			defer h.Close()
			if got, err := h.ReadAt(ctx, 0, 8); err != nil || string(got) != want {
				t.Fatalf("OpenFollow(%s) = %q, %v", p, got, err)
			}
		}
		follow(at("final-link"), "s")
		follow(at("acct", "sessions", "d", "link.jsonl"), "s")
		follow(at("evil", "sessions", "secret.jsonl"), "s")
		for _, p := range []string{at("acct"), at("pipe")} {
			if _, err := fx.FS.OpenFollow(ctx, p); !errors.Is(err, fs.ErrInvalid) {
				t.Fatalf("OpenFollow(%s) err = %v", p, err)
			}
		}
		viaHome, err := fx.FS.OpenRegular(ctx, at("linked-home", "sessions", "d", "ok.jsonl"))
		must(err)
		must(viaHome.Close())
		h, err := fx.FS.OpenRegular(ctx, at("acct", "sessions", "d", "ok.jsonl"))
		must(err)
		must(h.Close())
		for _, p := range []string{
			at("acct"),
			at("pipe"),
			at("final-link"),
			at("acct", "sessions", "d", "link.jsonl"),
			at("acct", "sessions", "hop", "secret.jsonl"),
			at("evil", "sessions", "secret.jsonl"),
			at("acct", "sessions") + "/d/../d/ok.jsonl",
		} {
			if h, err := fx.FS.OpenRegular(ctx, p); err == nil {
				_ = h.Close()
				t.Fatalf("opened %s", p)
			}
		}
		if _, err := fx.FS.OpenRegular(ctx, at("acct", "sessions", "d", "absent")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("absent err = %v", err)
		}
		if fx.Link != nil {
			must(fx.Link(at("acct", "sessions", "d", "ok.jsonl"), at("second-name")))
			if _, err := fx.FS.OpenRegular(ctx, at("second-name")); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("hard link err = %v", err)
			}
			linked, err := fx.FS.OpenFollow(ctx, at("second-name"))
			must(err)
			must(linked.Close())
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

	t.Run("MkdirAllCreatesMissingParentsAndRejectsFileInPath", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		deep := filepath.Join(root, "bots", "b1", "bin")
		if err := fsys.MkdirAll(ctx, deep, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := fsys.MkdirAll(ctx, deep, 0o755); err != nil {
			t.Fatalf("second MkdirAll on an existing dir: %v", err)
		}
		if info, err := fsys.Stat(ctx, deep); err != nil || !info.IsDir() {
			t.Fatalf("stat after MkdirAll = %v, %v; want a directory", info, err)
		}
		file := filepath.Join(root, "bots", "b1", "f")
		if err := fsys.WriteFileAtomic(ctx, file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := fsys.MkdirAll(ctx, filepath.Join(file, "sub"), 0o755); err == nil {
			t.Fatal("MkdirAll through a regular file must fail")
		}
	})

	t.Run("CanonicalizeResolvesLinksAndRefusesMissingOrRelativePaths", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		dir := filepath.Join(root, "canon", "real")
		if err := fsys.MkdirAll(ctx, dir, 0o755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "f")
		if err := fsys.WriteFileAtomic(ctx, file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		base, err := fsys.Canonicalize(ctx, root)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := fsys.Canonicalize(ctx, file); err != nil || got != filepath.Join(base, "canon", "real", "f") {
			t.Fatalf("canonicalize = %q, %v", got, err)
		}
		if _, err := fsys.Canonicalize(ctx, filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("missing err = %v", err)
		}
		if _, err := fsys.Canonicalize(ctx, "relative"); err == nil {
			t.Fatal("relative path must be refused")
		}
	})

	t.Run("OpenAppendPrivateAppendsAtTheEndAndRefusesLinks", func(t *testing.T) {
		fsys, root, symlink := newCase(t)
		p := filepath.Join(root, "spool")
		for _, chunk := range []string{"a\n", "b"} {
			h, err := fsys.OpenAppendPrivate(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Append(ctx, []byte(chunk)); err != nil {
				t.Fatal(err)
			}
			if err := h.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if err := h.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := fsys.ReadFile(ctx, p, 0); err != nil || string(got) != "a\nb" {
			t.Fatalf("content = %q, %v", got, err)
		}
		h, err := fsys.OpenAppendPrivate(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		if last, err := h.ReadAt(ctx, 2, 1); err != nil || string(last) != "b" {
			t.Fatalf("last byte = %q, %v", last, err)
		}
		if perms {
			if st, err := fsys.Stat(ctx, p); err != nil || st.Mode().Perm() != 0o600 {
				t.Fatalf("mode = %v, %v", st, err)
			}
		}
		link := filepath.Join(root, "link")
		if err := symlink(p, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if _, err := fsys.OpenAppendPrivate(ctx, link); err == nil {
			t.Fatal("appending through a symlink must be refused")
		}
		if _, err := fsys.OpenAppendPrivate(ctx, filepath.Join(root, "no", "dir")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("missing parent err = %v", err)
		}
	})

	t.Run("LockExclusiveBlocksUntilReleasedOrCanceled", func(t *testing.T) {
		fsys, root, _ := newCase(t)
		p := filepath.Join(root, "hook-spool.lock")
		first, err := fsys.LockExclusive(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if _, err := fsys.LockExclusive(cctx, p); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("second lock err = %v", err)
		}
		got := make(chan error, 1)
		go func() {
			second, err := fsys.LockExclusive(ctx, p)
			if err == nil {
				err = second.Close()
			}
			got <- err
		}()
		select {
		case err := <-got:
			t.Fatalf("lock was not exclusive: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-got:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("waiter never got the lock")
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
