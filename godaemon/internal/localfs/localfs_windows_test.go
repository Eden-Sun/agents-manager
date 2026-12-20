package localfs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func icacls(t *testing.T, path string, args ...string) string {
	t.Helper()
	out, err := exec.Command("icacls", append([]string{path}, args...)...).Output()
	if err != nil {
		t.Fatalf("icacls %v: %v", args, err)
	}
	return string(out)
}

func openToEveryone(t *testing.T, path string) {
	t.Helper()
	icacls(t, path, "/grant", "*S-1-1-0:R")
}

func aclEntries(t *testing.T, path string) int {
	t.Helper()
	n := 0
	for _, line := range strings.Split(icacls(t, path), "\n") {
		if strings.Contains(line, ":(") {
			n++
		}
	}
	return n
}

func TestPrivateFilesAreOwnerOnlyAndRestrictedWhenTooOpen(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "nested", "private")
	fsys := New()
	if err := fsys.MkdirAll(ctx, dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fsys.MkdirAll(ctx, dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if n := aclEntries(t, dir); n != 1 {
		t.Fatalf("dir entries = %d, want 1", n)
	}

	log := filepath.Join(dir, "log.txt")
	f, err := openPrivateAppend(log)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("one"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	openToEveryone(t, log)
	if n := aclEntries(t, log); n <= 1 {
		t.Fatalf("log entries after grant = %d, want more than 1", n)
	}
	f, err = openPrivateAppend(log)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("two"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if n := aclEntries(t, log); n != 1 {
		t.Fatalf("log entries after append = %d, want 1", n)
	}
	if got, err := os.ReadFile(log); err != nil || string(got) != "onetwo" {
		t.Fatalf("log = %q, %v", got, err)
	}

	f, err = createPrivateTruncate(log)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("3"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(log); err != nil || string(got) != "3" {
		t.Fatalf("log after truncate = %q, %v", got, err)
	}

	openToEveryone(t, log)
	if err := fsys.WriteFileAtomic(ctx, log, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := aclEntries(t, log); n != 1 {
		t.Fatalf("log entries after atomic write = %d, want 1", n)
	}
	if got, err := os.ReadFile(log); err != nil || string(got) != "replacement" {
		t.Fatalf("log after atomic write = %q, %v", got, err)
	}
	openToEveryone(t, log)
	gotText, err := readPrivate(log)
	if err != nil || gotText != "replacement" {
		t.Fatalf("readPrivate = %q, %v", gotText, err)
	}
	if n := aclEntries(t, log); n != 1 {
		t.Fatalf("log entries after readPrivate = %d, want 1", n)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("dir holds %d entries, want 1 (no temp file left behind)", len(entries))
	}

	if err := os.Link(log, filepath.Join(dir, "second-name.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivate(log); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("readPrivate on hard-linked file err = %v, want ErrPermission", err)
	}
}

func TestSharedDataDirectoryIsRefusedWithoutChangingIt(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	if err := EnsureDataDir(data); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDataDir(data); err != nil {
		t.Fatal(err)
	}
	openToEveryone(t, data)
	before := aclEntries(t, data)
	err := EnsureDataDir(data)
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("EnsureDataDir err = %v, want ErrPermission", err)
	}
	if !strings.Contains(err.Error(), "icacls") {
		t.Fatalf("EnsureDataDir err = %v, want icacls hint", err)
	}
	if n := aclEntries(t, data); n != before {
		t.Fatalf("entries changed from %d to %d", before, n)
	}
}

func TestDataDirectoryPassingAccessToChildrenIsRefused(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, grant string }{
		{"files", "*S-1-1-0:(OI)(IO)R"},
		{"directories", "*S-1-1-0:(CI)(IO)R"},
		{"creator-group", "*S-1-3-1:(OI)(CI)(IO)R"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := filepath.Join(t.TempDir(), tc.name)
			if err := EnsureDataDir(data); err != nil {
				t.Fatal(err)
			}
			icacls(t, data, "/grant", tc.grant)
			before := aclEntries(t, data)
			err := EnsureDataDir(data)
			if !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("EnsureDataDir err = %v, want ErrPermission", err)
			}
			if n := aclEntries(t, data); n != before {
				t.Fatalf("entries changed from %d to %d", before, n)
			}
			if err := New().MkdirAll(ctx, data, 0o700); err != nil {
				t.Fatal(err)
			}
			if n := aclEntries(t, data); n != 1 {
				t.Fatalf("entries after MkdirAll = %d, want 1", n)
			}
			if err := EnsureDataDir(data); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDataDirectoryTrustingOnlyTrustedAccountsIsAccepted(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	if err := EnsureDataDir(data); err != nil {
		t.Fatal(err)
	}
	icacls(t, data, "/grant", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F", "*S-1-3-0:(OI)(CI)(IO)F")
	before := aclEntries(t, data)
	if before <= 1 {
		t.Fatalf("entries = %d, want more than 1", before)
	}
	if err := EnsureDataDir(data); err != nil {
		t.Fatal(err)
	}
	if n := aclEntries(t, data); n != before {
		t.Fatalf("entries changed from %d to %d", before, n)
	}
}

func TestLockExclusiveIsExclusiveUntilDropped(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "daemon.lock")
	first, err := New().LockExclusive(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	firstFile, ok := first.(*os.File)
	if !ok {
		t.Fatalf("lock handle type %T, want *os.File", first)
	}
	if _, err := firstFile.WriteString("pid 1"); err != nil {
		t.Fatal(err)
	}
	blocked, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := New().LockExclusive(blocked, path); err == nil {
		t.Fatal("second lock succeeded while first was held")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "pid 1" {
		t.Fatalf("lock file = %q, %v", got, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := New().LockExclusive(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCanonicalPathsHaveNoVerbatimPrefix(t *testing.T) {
	dir, err := New().Canonicalize(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(dir, `\\?\`) {
		t.Fatalf("canonical path %q still has verbatim prefix", dir)
	}
	if got := stripVerbatim(`\\?\UNC\server\share\x`); got != `\\server\share\x` {
		t.Fatalf("stripVerbatim UNC = %q", got)
	}
}

func TestMkdirAllWithGroupOtherPermLeavesExistingDirAlone(t *testing.T) {
	ctx := context.Background()
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	openToEveryone(t, shared)
	before := aclEntries(t, shared)
	if err := New().MkdirAll(ctx, shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if n := aclEntries(t, shared); n != before {
		t.Fatalf("entries changed from %d to %d: loose MkdirAll must not tighten an existing dir", before, n)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("mklink /J unavailable: %v (%s)", err, out)
	}
	if err := New().MkdirAll(ctx, link, 0o755); err != nil {
		t.Fatalf("MkdirAll on junction: %v", err)
	}
	regular := filepath.Join(t.TempDir(), "regular")
	if err := os.WriteFile(regular, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := New().MkdirAll(ctx, regular, 0o755); err == nil {
		t.Fatal("MkdirAll on a regular file succeeded, want error")
	}
	nested := filepath.Join(t.TempDir(), "created", "nested")
	if err := New().MkdirAll(ctx, nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(nested); err != nil || !st.IsDir() {
		t.Fatalf("nested dir not created: %v", err)
	}
}

func TestAtomicWriteInheritsParentDACLWhenModeAllowsOthers(t *testing.T) {
	ctx := context.Background()
	parent := filepath.Join(t.TempDir(), "parent")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	icacls(t, parent, "/grant", "*S-1-5-18:(OI)(CI)F")
	shared := filepath.Join(parent, "shared.txt")
	if err := New().WriteFileAtomic(ctx, shared, []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := aclEntries(t, shared); n <= 1 {
		t.Fatalf("0644 file entries = %d, want inherited parent DACL with more than 1", n)
	}
	private := filepath.Join(parent, "private.txt")
	if err := New().WriteFileAtomic(ctx, private, []byte("p"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := aclEntries(t, private); n != 1 {
		t.Fatalf("0600 file entries = %d, want 1", n)
	}
}

func TestOpenRegularReadsAPlainFileAndRefusesDirHardlinkAndReparse(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "t.jsonl")
	if err := os.WriteFile(plain, []byte("line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenRegularFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil || string(b) != "line\n" {
		t.Fatalf("read = %q, %v", b, err)
	}
	if _, err := OpenRegularFile(dir); err == nil {
		t.Fatal("OpenRegular on a directory succeeded, want error")
	}
	linked := filepath.Join(dir, "linked.jsonl")
	if err := os.Link(plain, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRegularFile(plain); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("OpenRegular on hard-linked file err = %v, want ErrPermission", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, dir).CombinedOutput(); err != nil {
		t.Skipf("mklink /J unavailable: %v (%s)", err, out)
	}
	if _, err := OpenRegularFile(link); err == nil {
		t.Fatal("OpenRegular on a junction succeeded, want error")
	}
}

func TestAtomicWriteRespectsReaderDenyingDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "held.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := openWinInherit(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.OPEN_EXISTING)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := New().WriteFileAtomic(t.Context(), path, []byte("replacement"), 0o600); err == nil {
		t.Fatal("replaced a file whose reader denied delete sharing")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "original" {
		t.Fatalf("original file after refused replacement = %q, %v", got, err)
	}
}
