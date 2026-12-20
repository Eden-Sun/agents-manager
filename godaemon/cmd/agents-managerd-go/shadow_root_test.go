package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func refused(err error) bool {
	var pe *ports.PortError
	return errors.As(err, &pe)
}

func TestShadowWritesCannotEscapeTheRootThroughASymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink escape and file modes; Windows uses DACLs and reparse points")
	}
	c := shadowCore(t, nil)
	fsys := c.rt.LocalFS
	ctx := context.Background()
	root := c.shadowRoot
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "esc")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	before := c.deny.Calls()
	if err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "esc", "planted"), []byte("x"), 0o600); err == nil {
		t.Error("WriteFileAtomic followed a symlink out of the shadow root")
	}
	if err := fsys.MkdirAll(ctx, filepath.Join(root, "esc", "sub", "dir"), 0o700); err == nil {
		t.Error("MkdirAll followed a symlink out of the shadow root")
	}
	if h, err := fsys.OpenAppendPrivate(ctx, filepath.Join(root, "esc", "log")); err == nil {
		h.Close()
		t.Error("OpenAppendPrivate followed a symlink out of the shadow root")
	}
	if l, err := fsys.LockExclusive(ctx, filepath.Join(root, "esc", "lock")); err == nil {
		l.Close()
		t.Error("LockExclusive followed a symlink out of the shadow root")
	}
	if err := fsys.Chmod(ctx, filepath.Join(root, "link"), 0o600); err == nil {
		t.Error("Chmod followed a symlink out of the shadow root")
	}
	if err := fsys.Remove(ctx, filepath.Join(root, "esc", "victim")); err == nil {
		t.Error("Remove reached through a symlink out of the shadow root")
	}
	if err := os.WriteFile(filepath.Join(root, "inside"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsys.Rename(ctx, filepath.Join(root, "inside"), filepath.Join(root, "esc", "moved")); err == nil {
		t.Error("Rename moved a file out of the shadow root through a symlink")
	}
	if err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "..", filepath.Base(outside), "planted"), []byte("x"), 0o600); !refused(err) {
		t.Errorf("a .. path out of the root must be refused by the port, got %v", err)
	}
	if c.deny.Calls() == before {
		t.Error("escapes must be counted as refused calls")
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("nothing may be created outside the shadow root, found %v", entries)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Fatal("the outside file was changed")
	}
	if st, _ := os.Stat(victim); st.Mode().Perm() != 0o644 {
		t.Fatalf("the outside file's mode was changed: %v", st.Mode())
	}
	if err := fsys.MkdirAll(ctx, filepath.Join(root, "ok", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fsys.WriteFileAtomic(ctx, filepath.Join(root, "ok", "nested", "f"), []byte("z"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "ok", "nested", "f")); err != nil || string(got) != "z" {
		t.Fatalf("a write inside the root must still work: %q %v", got, err)
	}
}

func TestTheShadowRootIsADedicatedResolvedTempSubdir(t *testing.T) {
	opts := shadowOptions(t)
	root, err := shadowRootOf(opts.shadowDB, opts.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if resolved, _ := filepath.EvalSymlinks(filepath.Dir(opts.shadowDB)); root != resolved {
		t.Fatalf("root = %s, want the resolved %s", root, resolved)
	}
	if _, err := shadowRootOf(filepath.Join(os.TempDir(), "agm-shadow.sqlite3"), opts.dataDir); err == nil {
		t.Error("the temp dir itself is shared, not a dedicated shadow root")
	}
	if err := os.MkdirAll(filepath.Join(opts.dataDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := shadowRootOf(filepath.Join(opts.dataDir, "sub", "db.sqlite3"), opts.dataDir); err == nil {
		t.Error("a root inside the live data dir must be refused")
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(opts.dataDir, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := shadowRootOf(filepath.Join(alias, "db.sqlite3"), opts.dataDir); err == nil {
		t.Error("a symlink alias of the live data dir must be refused after resolution")
	}
}

func TestShadowWritesRefuseAHardLinkSharedWithAnOutsideFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX hardlink and file-mode semantics; Windows differs")
	}
	c := shadowCore(t, nil)
	fsys := c.rt.LocalFS
	ctx := context.Background()
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(c.shadowRoot, "hard")
	if err := os.Link(victim, link); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if err := fsys.Chmod(ctx, link, 0o600); !refused(err) {
		t.Errorf("Chmod on a hard link shared with an outside file must be refused, got %v", err)
	}
	if h, err := fsys.OpenAppendPrivate(ctx, link); !refused(err) {
		if h != nil {
			h.Close()
		}
		t.Errorf("append to a shared hard link must be refused, got %v", err)
	}
	if l, err := fsys.LockExclusive(ctx, link); !refused(err) {
		if l != nil {
			l.Close()
		}
		t.Errorf("lock on a shared hard link must be refused, got %v", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Fatalf("the outside file's content was changed: %q", got)
	}
	if st, _ := os.Stat(victim); st.Mode().Perm() != 0o644 {
		t.Fatalf("the outside file's mode was changed: %v", st.Mode())
	}
	own := filepath.Join(c.shadowRoot, "own")
	if err := os.WriteFile(own, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fsys.Chmod(ctx, own, 0o600); err != nil {
		t.Fatalf("Chmod on a sole-link file inside the root must still work: %v", err)
	}
	if err := fsys.Chmod(ctx, c.shadowRoot, 0o700); err != nil {
		t.Fatalf("Chmod on a directory inside the root must still work: %v", err)
	}
}

func TestBuildCoreRefusesADBThatResolvesIntoAnotherTempWorkdir(t *testing.T) {
	opts := shadowOptions(t)
	other := filepath.Join(t.TempDir(), "agm.sqlite3")
	if err := os.Rename(opts.shadowDB, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, opts.shadowDB); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := buildCoreForTest(t, opts); err == nil {
		c.state.Stop()
		c.conn.Close()
		c.shadowDir.Close()
		t.Fatal("a shadow db that resolves into another temp workdir must be refused")
	}
	assertUntouchedDB(t, other, before)
}

func assertUntouchedDB(t *testing.T, path string, before []byte) {
	t.Helper()
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("%s was modified (journal mode header %v -> %v)", path, before[18:20], after[18:20])
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("SQLite left %s%s beside a db it must not open: %v", path, suffix, err)
		}
	}
}

func TestBuildCoreRunsSQLiteOnlyOnAPrivateCopyNeverOnTheGivenDB(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory-mode (0700) assertion; Windows uses DACLs")
	}
	opts := shadowOptions(t)
	before, err := os.ReadFile(opts.shadowDB)
	if err != nil {
		t.Fatal(err)
	}
	if before[18] != 1 {
		t.Fatalf("fixture must start in rollback-journal mode, header %v", before[18:20])
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	var seq int
	var name, file string
	if err := c.conn.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(c.shadowRoot, c.shadowWork)
	if filepath.Dir(file) != work || !strings.HasPrefix(c.shadowWork, ".agm-core-") {
		t.Fatalf("the pool must sit on the private copy under %s, got %s", work, file)
	}
	if st, err := os.Stat(work); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("the private work dir must be 0700: %v %v", st, err)
	}
	assertUntouchedDB(t, opts.shadowDB, before)
	c.shutdown(nil)
	if _, err := os.Lstat(work); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("shutdown must remove the private work dir: %v", err)
	}
}

func TestBuildCoreRefusesAShadowDBWithAnUnmergedWAL(t *testing.T) {
	opts := shadowOptions(t)
	if err := os.WriteFile(opts.shadowDB+"-wal", []byte("pending"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := buildCoreForTest(t, opts); err == nil {
		c.shutdown(nil)
		t.Fatal("a shadow db with an unmerged -wal must be refused instead of copied without it")
	}
}

func TestBuildCoreRefusesASymlinkSourceWhoseRealNameHasTheWAL(t *testing.T) {
	opts := shadowOptions(t)
	real := filepath.Join(filepath.Dir(opts.shadowDB), "real.sqlite3")
	if err := os.Rename(opts.shadowDB, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.sqlite3", opts.shadowDB); err != nil {
		t.Fatal(err)
	}
	if c, err := buildCoreForTest(t, opts); err == nil {
		c.shutdown(nil)
		t.Fatal("a symlink source must be refused: its -wal sits beside the real name, not the alias")
	}
	assertNoPrivateCopies(t, filepath.Dir(real))
}

func TestBuildCoreRefusesASourceWithCommittedRowsStillInTheWAL(t *testing.T) {
	opts := shadowOptions(t)
	w, err := sql.Open("sqlite", "file:"+opts.shadowDB+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.SetMaxOpenConns(1)
	if _, err := w.Exec("CREATE TABLE wal_probe(x); INSERT INTO wal_probe VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(opts.shadowDB + "-wal"); err != nil || st.Size() == 0 {
		t.Fatalf("fixture must leave committed rows in the -wal: %v %v", st, err)
	}
	if c, err := buildCoreForTest(t, opts); err == nil {
		c.shutdown(nil)
		t.Fatal("a source with committed rows in its -wal must be refused instead of copied without them")
	}
	assertNoPrivateCopies(t, filepath.Dir(opts.shadowDB))
}

func TestBuildCoreRemovesThePrivateCopyWhenWiringOrValidationFails(t *testing.T) {
	saved := domains
	t.Cleanup(func() { domains = saved })
	for name, bad := range map[string]func(*core) error{
		"wire":     func(*core) error { return errors.New("boom") },
		"validate": func(c *core) error { c.rt.LocalFS = nil; return nil },
	} {
		domains = append(slices.Clone(saved), domain{"broken", bad})
		opts := shadowOptions(t)
		if c, err := buildCoreForTest(t, opts); err == nil {
			c.shutdown(nil)
			t.Fatalf("%s failure must fail buildCore", name)
		}
		assertNoPrivateCopies(t, filepath.Dir(opts.shadowDB))
	}
}

func assertNoPrivateCopies(t *testing.T, root string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(root, ".agm-core-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Errorf("a failed buildCore must remove its private copy, found %v", left)
	}
}

func TestShadowAtomicWriteInvokesPreRenameCheck(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	path := filepath.Join(c.shadowRoot, "checked-config.toml")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	reject := errors.New("changed")
	calls := 0
	err := c.rt.LocalFS.WriteFileAtomicChecked(ctx, path, []byte("new"), 0600, func() error { calls++; return reject })
	if !errors.Is(err, reject) || calls != 1 {
		t.Fatalf("check calls=%d err=%v", calls, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "old" {
		t.Fatalf("disk=%q err=%v", b, err)
	}
	err = c.rt.LocalFS.WriteFileAtomicChecked(ctx, path, []byte("new"), 0600, func() error { calls++; return nil })
	if err != nil || calls != 2 {
		t.Fatalf("check calls=%d err=%v", calls, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "new" {
		t.Fatalf("disk=%q err=%v", b, err)
	}
}
