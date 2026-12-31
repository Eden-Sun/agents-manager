//go:build unix

package outbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func expiredSetup(t *testing.T) (dataDir, expiredDir string) {
	t.Helper()
	dataDir = t.TempDir()
	expiredDir = filepath.Join(dataDir, "outbox-expired", "bot1")
	if err := os.MkdirAll(expiredDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dataDir, expiredDir
}

func TestExpiredDirForOnlyBotIDs(t *testing.T) {
	for _, bad := range []string{"", "../x", "a/b", "a.b", "a b"} {
		if _, ok := ExpiredDirFor("/data", bad); ok {
			t.Fatalf("ExpiredDirFor accepted %q", bad)
		}
	}
	dir, ok := ExpiredDirFor("/data", "bot1")
	if !ok || dir != "/data/outbox-expired/bot1" {
		t.Fatalf("ExpiredDirFor = %q, %v", dir, ok)
	}
}

func TestExpiredKeepDaysOrDefaultBounds(t *testing.T) {
	if got := ExpiredKeepDaysOrDefault(0); got != 7 {
		t.Fatalf("0 -> %d, want 7", got)
	}
	if got := ExpiredKeepDaysOrDefault(-3); got != 7 {
		t.Fatalf("-3 -> %d, want 7", got)
	}
	if got := ExpiredKeepDaysOrDefault(3); got != 3 {
		t.Fatalf("3 -> %d, want 3", got)
	}
}

func TestListExpiredLocalFiltersAndTimes(t *testing.T) {
	dataDir, expiredDir := expiredSetup(t)
	start := time.Now().Unix()
	write(t, filepath.Join(expiredDir, "older.txt"), "x")
	write(t, filepath.Join(expiredDir, "sub", "newer.txt"), "y")
	write(t, filepath.Join(expiredDir, ".hidden"), "h")
	write(t, filepath.Join(expiredDir, "key.pem"), "k")
	write(t, filepath.Join(expiredDir, "dbcopy.txt"), "SQLite format 3\x00rest")
	outside := filepath.Join(dataDir, "outside.txt")
	write(t, outside, "out")
	if err := os.Symlink(outside, filepath.Join(expiredDir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	files, ok := ListExpiredLocal(dataDir, "bot1", 2)
	if !ok {
		t.Fatal("ListExpiredLocal not ok")
	}
	if len(files) != 2 {
		t.Fatalf("files = %+v, want exactly older.txt and sub/newer.txt", files)
	}
	for i := 1; i < len(files); i++ {
		if files[i-1].ExpiredAt < files[i].ExpiredAt {
			t.Fatalf("not newest-first: %+v", files)
		}
	}
	for _, f := range files {
		if f.ExpiredAt < start {
			t.Fatalf("%s expired_at %d before test start %d", f.Name, f.ExpiredAt, start)
		}
		if f.DeleteAt-f.ExpiredAt != 2*86400 {
			t.Fatalf("%s delete_at-expired_at = %d, want %d", f.Name, f.DeleteAt-f.ExpiredAt, 2*86400)
		}
	}
}

func TestListExpiredLocalMissingDirIsEmpty(t *testing.T) {
	dataDir := t.TempDir()
	files, ok := ListExpiredLocal(dataDir, "bot1", 7)
	if !ok || len(files) != 0 {
		t.Fatalf("files=%v ok=%v, want empty ok", files, ok)
	}
}

func TestRestoreExpiredLocalFreshClockAndPerms(t *testing.T) {
	dataDir, expiredDir := expiredSetup(t)
	src := filepath.Join(expiredDir, "sub", "report.pdf")
	write(t, src, "pdf-body")
	old := time.Unix(1700000000, 0)
	if err := os.Chtimes(src, old, old); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Unix()
	name, err := RestoreExpiredLocal(dataDir, "bot1", "sub/report.pdf")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now().Unix()
	if name != "sub/report.pdf" {
		t.Fatalf("restored name = %q", name)
	}
	live := filepath.Join(dataDir, "outbox", "bot1", "sub", "report.pdf")
	fi, err := os.Stat(live)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("live file mode = %o, want 600", fi.Mode().Perm())
	}
	if mt := fi.ModTime().Unix(); mt < before || mt > after {
		t.Fatalf("mtime %d outside [%d,%d]", mt, before, after)
	}
	body, err := os.ReadFile(live)
	if err != nil || string(body) != "pdf-body" {
		t.Fatalf("body=%q err=%v", body, err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("expired source still there (err=%v)", err)
	}
	dirFi, err := os.Stat(filepath.Join(dataDir, "outbox", "bot1"))
	if err != nil {
		t.Fatal(err)
	}
	if dirFi.Mode().Perm() != 0o700 {
		t.Fatalf("created live dir mode = %o, want 700", dirFi.Mode().Perm())
	}
}

func TestRestoreExpiredLocalCollisionKeepsBoth(t *testing.T) {
	dataDir, expiredDir := expiredSetup(t)
	liveDir := filepath.Join(dataDir, "outbox", "bot1")
	write(t, filepath.Join(liveDir, "report.pdf"), "live-one")
	write(t, filepath.Join(liveDir, "report (2).pdf"), "live-two")
	write(t, filepath.Join(expiredDir, "report.pdf"), "expired-copy")
	name, err := RestoreExpiredLocal(dataDir, "bot1", "report.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if name != "report (3).pdf" {
		t.Fatalf("restored name = %q, want report (3).pdf", name)
	}
	b1, _ := os.ReadFile(filepath.Join(liveDir, "report.pdf"))
	b2, _ := os.ReadFile(filepath.Join(liveDir, "report (2).pdf"))
	b3, _ := os.ReadFile(filepath.Join(liveDir, "report (3).pdf"))
	if string(b1) != "live-one" || string(b2) != "live-two" || string(b3) != "expired-copy" {
		t.Fatalf("bodies: %q %q %q", b1, b2, b3)
	}
}

func TestRestoreExpiredLocalRefusals(t *testing.T) {
	dataDir, expiredDir := expiredSetup(t)
	write(t, filepath.Join(expiredDir, "key.pem"), "k")
	write(t, filepath.Join(expiredDir, "dbcopy.txt"), "SQLite format 3\x00rest")
	outside := filepath.Join(dataDir, "outside.txt")
	write(t, outside, "out")
	if err := os.Symlink(outside, filepath.Join(expiredDir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	otherDir := filepath.Join(dataDir, "outbox-expired", "bot2")
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(otherDir, "theirs.txt"), "theirs")
	cases := []struct {
		name string
		want error
	}{
		{"key.pem", ErrInvalid},
		{"dbcopy.txt", ErrInvalid},
		{"link.txt", ErrInvalid},
		{"../bot1/key.pem", ErrInvalid},
		{"theirs.txt", ErrGone},
		{"missing.txt", ErrGone},
	}
	for _, c := range cases {
		if _, err := RestoreExpiredLocal(dataDir, "bot1", c.name); !errors.Is(err, c.want) {
			t.Fatalf("restore %q err = %v, want %v", c.name, err, c.want)
		}
	}
	bot2Body, err := os.ReadFile(filepath.Join(otherDir, "theirs.txt"))
	if err != nil || string(bot2Body) != "theirs" {
		t.Fatalf("other bot file touched: %q %v", bot2Body, err)
	}
}
