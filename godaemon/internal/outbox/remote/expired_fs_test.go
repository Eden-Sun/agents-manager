//go:build unix

package remote

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const fakeFindScript = `#!/bin/sh
case "$*" in
  *"-delete"*)
    out=""; skip=0
    for a in "$@"; do
      if [ $skip = 1 ]; then skip=0; case "$a" in +*) out="$out ! -newer $AM_FAKE_REF";; esac; continue; fi
      case "$a" in -mmin|-cmin) skip=1;; *) out="$out $a";; esac
    done
    exec /usr/bin/find $out
    ;;
  *"-mmin +60"*)
    printf '%s\n' "$AM_FAKE_OLD"
    ;;
  *)
    exec /usr/bin/find "$@"
    ;;
esac
`

func fakeFindEnv(t *testing.T, oldList, ref string) (string, []string) {
	t.Helper()
	bin := t.TempDir()
	writeExec(t, filepath.Join(bin, "find"), fakeFindScript)
	env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "AM_FAKE_OLD=" + oldList, "AM_FAKE_REF=" + ref}
	return bin, env
}

func refAt(t *testing.T, dir string, when time.Time) string {
	t.Helper()
	p := filepath.Join(dir, "ref")
	must(t, os.WriteFile(p, []byte("r"), 0o600))
	must(t, os.Chtimes(p, when, when))
	return p
}

func TestRemoteListMovesExpiredFilesToKeptArea(t *testing.T) {
	base, _ := box(t)
	liveDir := filepath.Join(base, "outbox", "01BOT")
	must(t, os.MkdirAll(filepath.Join(liveDir, "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(liveDir, "old.txt"), []byte("old-body"), 0o644))
	must(t, os.WriteFile(filepath.Join(liveDir, "sub", "deep.txt"), []byte("deep-body"), 0o644))
	must(t, os.WriteFile(filepath.Join(liveDir, "fresh.txt"), []byte("fresh"), 0o644))
	_, env := fakeFindEnv(t, "./old.txt\n./sub/deep.txt", refAt(t, base, time.Now()))
	out := shOut(t, ListScript(physical(t, liveDir), 0), env...)
	expiredDir := filepath.Join(base, "outbox-expired", "01BOT")
	for _, rel := range []string{"old.txt", filepath.Join("sub", "deep.txt")} {
		if _, err := os.Stat(filepath.Join(liveDir, rel)); !os.IsNotExist(err) {
			t.Fatalf("%s still in live dir (err=%v)", rel, err)
		}
		fi, err := os.Stat(filepath.Join(expiredDir, rel))
		if err != nil {
			t.Fatalf("moved file missing: %v", err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 600", rel, fi.Mode().Perm())
		}
	}
	dirmode := func(p string) os.FileMode {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	if got := dirmode(filepath.Join(base, "outbox-expired")); got != 0o700 {
		t.Fatalf("expired root mode = %o, want 700", got)
	}
	if got := dirmode(filepath.Join(expiredDir, "sub")); got != 0o700 {
		t.Fatalf("expired subdir mode = %o, want 700", got)
	}
	body, _ := os.ReadFile(filepath.Join(expiredDir, "old.txt"))
	if string(body) != "old-body" {
		t.Fatalf("moved body = %q", body)
	}
	files, ok := ParseList(out, uint64(time.Now().Unix()))
	if !ok {
		t.Fatalf("list output unparsable: %q", out)
	}
	var namesList []string
	for _, f := range files {
		namesList = append(namesList, f.Name)
	}
	if strings.Join(namesList, ",") != "fresh.txt" {
		t.Fatalf("live list = %v, want [fresh.txt]", namesList)
	}
}

func TestRemoteListExpiredScriptPurgesPastKeepDays(t *testing.T) {
	base, _ := box(t)
	expiredDir := filepath.Join(base, "outbox-expired", "01BOT")
	must(t, os.MkdirAll(filepath.Join(expiredDir, "sub"), 0o700))
	now := time.Now()
	keep := filepath.Join(expiredDir, "keep.txt")
	purge := filepath.Join(expiredDir, "purge.txt")
	must(t, os.WriteFile(keep, []byte("k"), 0o600))
	must(t, os.WriteFile(purge, []byte("p"), 0o600))
	must(t, os.Chtimes(keep, now.Add(-24*time.Hour), now.Add(-24*time.Hour)))
	must(t, os.Chtimes(purge, now.Add(-9*24*time.Hour), now.Add(-9*24*time.Hour)))
	_, env := fakeFindEnv(t, "", refAt(t, base, now.Add(-8*24*time.Hour)))
	out := shOut(t, ListExpiredScript(physical(t, expiredDir), 7), env...)
	if _, err := os.Stat(purge); !os.IsNotExist(err) {
		t.Fatalf("past-keep file still there (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(expiredDir, "sub")); !os.IsNotExist(err) {
		t.Fatalf("empty expired subdir still there (err=%v)", err)
	}
	files, ok := ParseExpiredList(out, 7)
	if !ok || len(files) != 1 || files[0].Name != "keep.txt" {
		t.Fatalf("expired list = %+v ok=%v out=%q", files, ok, out)
	}
	if files[0].DeleteAt-files[0].ExpiredAt != 7*86400 {
		t.Fatalf("delete window = %d, want %d", files[0].DeleteAt-files[0].ExpiredAt, 7*86400)
	}
}

func TestRemoteListDoesNotMoveThroughSymlinkedExpiredRoot(t *testing.T) {
	base, _ := box(t)
	liveDir := filepath.Join(base, "outbox", "01BOT")
	must(t, os.MkdirAll(liveDir, 0o755))
	must(t, os.WriteFile(filepath.Join(liveDir, "old.txt"), []byte("old"), 0o644))
	outside := filepath.Join(base, "outside")
	must(t, os.MkdirAll(outside, 0o755))
	must(t, os.WriteFile(filepath.Join(outside, "precious.txt"), []byte("keep"), 0o600))
	must(t, os.Symlink(outside, filepath.Join(base, "outbox-expired")))
	_, env := fakeFindEnv(t, "./old.txt", refAt(t, base, time.Now()))
	_ = shOut(t, ListScript(physical(t, liveDir), 0), env...)
	if _, err := os.Stat(filepath.Join(liveDir, "old.txt")); err != nil {
		t.Fatalf("old file must stay when expired root is a symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("file moved through symlink (err=%v)", err)
	}
	b, _ := os.ReadFile(filepath.Join(outside, "precious.txt"))
	if string(b) != "keep" {
		t.Fatalf("precious changed: %q", b)
	}
}

func TestRestoreRemotePythonMatchesGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/outbox_restore_remote.py")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != restoreRemotePy {
		t.Fatal("restore_remote.py drifted from testdata/outbox_restore_remote.py")
	}
}

func TestParseRestoreResultOutcomes(t *testing.T) {
	name, kind, _ := ParseRestoreResult("restored sub/report (2).pdf\n")
	if kind != RestoreDone || name != "sub/report (2).pdf" {
		t.Fatalf("%q %v", name, kind)
	}
	for in, want := range map[string]RestoreOutcome{
		"gone":        RestoreGone,
		"untrusted":   RestoreInvalid,
		"changed":     RestoreChanged,
		"unavailable": RestoreUnavailable,
		"failed: x":   RestoreFailed,
		"":            RestoreFailed,
	} {
		if _, kind, _ := ParseRestoreResult(in); kind != want {
			t.Fatalf("%q -> %v, want %v", in, kind, want)
		}
	}
}

func TestRestoreExpiredRemoteEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 missing")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := RemoteDir(home, "", false, botID)
	expiredDir, _ := RemoteExpiredDir(home, "", false, botID)
	must(t, os.MkdirAll(filepath.Join(expiredDir, "sub"), 0o700))
	must(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(expiredDir, "sub", "report.pdf"), []byte("expired-copy"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "sub", "report.pdf"), []byte("live-one"), 0o644))
	conn := &fakeConn{name: "outbox-restore-box", home: home}
	conn.connected.Store(true)
	conn.stdin = func(script string, data []byte) ([]byte, error) {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Stdin = bytes.NewReader(data)
		return cmd.Output()
	}
	tg := &Target{Conn: conn, Dir: dir, ExpiredDir: expiredDir}
	before := time.Now().Unix()
	restored, err := RestoreExpired(context.Background(), tg, "sub/report.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if restored != "sub/report (2).pdf" {
		t.Fatalf("restored = %q", restored)
	}
	liveBody, _ := os.ReadFile(filepath.Join(dir, "sub", "report.pdf"))
	backBody, _ := os.ReadFile(filepath.Join(dir, "sub", "report (2).pdf"))
	if string(liveBody) != "live-one" || string(backBody) != "expired-copy" {
		t.Fatalf("bodies %q %q", liveBody, backBody)
	}
	fi, err := os.Stat(filepath.Join(dir, "sub", "report (2).pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("restored mode = %o, want 600", fi.Mode().Perm())
	}
	if fi.ModTime().Unix() < before {
		t.Fatalf("restored mtime %d before restore %d", fi.ModTime().Unix(), before)
	}
	if _, err := os.Stat(filepath.Join(expiredDir, "sub", "report.pdf")); !os.IsNotExist(err) {
		t.Fatalf("expired source still there (err=%v)", err)
	}

	must(t, os.WriteFile(filepath.Join(expiredDir, "dbcopy.txt"), []byte("SQLite format 3\x00x"), 0o600))
	if _, err := RestoreExpired(context.Background(), tg, "dbcopy.txt"); lcOf(t, err).Kind != ports.LcBadValue {
		t.Fatalf("db content must be refused: %v", err)
	}
	outside := filepath.Join(home, "outside.txt")
	must(t, os.WriteFile(outside, []byte("out"), 0o600))
	must(t, os.Symlink(outside, filepath.Join(expiredDir, "link.txt")))
	if _, err := RestoreExpired(context.Background(), tg, "link.txt"); lcOf(t, err).Kind != ports.LcBadValue {
		t.Fatalf("symlink must be refused: %v", err)
	}
	if _, err := RestoreExpired(context.Background(), tg, "key.pem"); lcOf(t, err).Kind != ports.LcBadValue {
		t.Fatalf("blocked name must be refused before ssh: %v", err)
	}
	if _, err := RestoreExpired(context.Background(), tg, "missing.txt"); lcOf(t, err).Kind != ports.LcNotFoundValue {
		t.Fatalf("missing must be gone: %v", err)
	}

	weird := "one ' ; literal.txt"
	must(t, os.WriteFile(filepath.Join(expiredDir, weird), []byte("weird"), 0o600))
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	restored, err = RestoreExpired(context.Background(), tg, weird)
	if err != nil {
		t.Fatal(err)
	}
	if restored != weird {
		t.Fatalf("weird restored = %q", restored)
	}
	dirmode := func(p string) os.FileMode {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	if got := dirmode(dir); got != 0o700 {
		t.Fatalf("created live dir mode = %o, want 700", got)
	}
}

func TestRemoteExpireListAndRestoreShareTheRemoteDirs(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 missing")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	dir, _ := RemoteDir(home, "", false, botID)
	expiredDir, _ := RemoteExpiredDir(home, "", false, botID)
	must(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "sub", "old.txt"), []byte("old-body"), 0o644))
	_, env := fakeFindEnv(t, "./sub/old.txt", refAt(t, home, time.Now().Add(-30*24*time.Hour)))

	live, ok := ParseList(shOut(t, ListScript(dir, 7), env...), uint64(time.Now().Unix()))
	if !ok || len(live) != 0 {
		t.Fatalf("live list = %+v ok=%v", live, ok)
	}
	expired, ok := ParseExpiredList(shOut(t, ListExpiredScript(expiredDir, 7), env...), 7)
	if !ok || len(expired) != 1 || expired[0].Name != "sub/old.txt" {
		t.Fatalf("expired list = %+v ok=%v", expired, ok)
	}

	conn := &fakeConn{name: "outbox-roundtrip-box", home: home}
	conn.connected.Store(true)
	conn.stdin = func(script string, data []byte) ([]byte, error) {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Stdin = bytes.NewReader(data)
		return cmd.Output()
	}
	restored, err := RestoreExpired(context.Background(), &Target{Conn: conn, Dir: dir, ExpiredDir: expiredDir}, expired[0].Name)
	must(t, err)
	body, err := os.ReadFile(filepath.Join(dir, "sub", "old.txt"))
	must(t, err)
	if restored != "sub/old.txt" || string(body) != "old-body" {
		t.Fatalf("restored %q body %q", restored, body)
	}
}

func TestRemoteListDeletesBlockedFilesAtExpiryInsteadOfKeepingThem(t *testing.T) {
	blocked := map[string]string{
		"key.pem":         "x",
		"KEY.PEM":         "x",
		".env":            "x",
		"copy.db":         "x",
		"app.db-wal":      "x",
		"auth.json":       "x",
		"id_ed25519.pub":  "x",
		".hidden/a.txt":   "x",
		"x.db/note.txt":   "x",
		"notes.txt":       "-----BEGIN PRIVATE KEY-----\nabc\n",
		"ssh.txt":         "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n",
		"sqlite-copy.txt": "SQLite format 3\x00rest",
	}
	kept := map[string]string{
		"report.txt": "plain",
		"cert.txt":   "-----BEGIN CERTIFICATE-----\nabc\n",
	}
	for _, symlinkedRoot := range []bool{false, true} {
		home, err := filepath.EvalSymlinks(t.TempDir())
		must(t, err)
		dir, _ := RemoteDir(home, "", false, botID)
		expiredDir, _ := RemoteExpiredDir(home, "", false, botID)
		var old []string
		for _, set := range []map[string]string{blocked, kept} {
			for name, body := range set {
				p := filepath.Join(dir, filepath.FromSlash(name))
				must(t, os.MkdirAll(filepath.Dir(p), 0o700))
				must(t, os.WriteFile(p, []byte(body), 0o600))
				old = append(old, "./"+name)
			}
		}
		if symlinkedRoot {
			must(t, os.Symlink(t.TempDir(), filepath.Dir(expiredDir)))
		}
		_, env := fakeFindEnv(t, strings.Join(old, "\n"), refAt(t, home, time.Now().Add(-30*24*time.Hour)))
		shOut(t, ListScript(dir, 7), env...)
		for name := range blocked {
			for _, root := range []string{dir, expiredDir} {
				if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); !os.IsNotExist(err) {
					t.Fatalf("symlinkedRoot=%v: blocked %s survived under %s (err=%v)", symlinkedRoot, name, root, err)
				}
			}
		}
		for name := range kept {
			root := expiredDir
			if symlinkedRoot {
				root = dir
			}
			if _, err := os.Stat(filepath.Join(root, name)); err != nil {
				t.Fatalf("symlinkedRoot=%v: %s should be under %s: %v", symlinkedRoot, name, root, err)
			}
		}
	}
}
