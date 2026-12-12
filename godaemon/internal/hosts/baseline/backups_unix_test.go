//go:build linux || darwin

package baseline

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

type entry struct {
	path  string
	data  string
	mode  fs.FileMode
	mtime int64
	ctime int64
}

func snapshot(t *testing.T, root string) []entry {
	t.Helper()
	var out []entry
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		e := entry{path: p, mode: info.Mode()}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			e.mtime = info.ModTime().UnixNano()
			e.ctime = ctimeNanos(st)
		}
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.data = string(b)
		}
		out = append(out, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func runScript(t *testing.T, home, script string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("the script always exits 0: %v", err)
	}
	return stdout.String()
}

func newHome(t *testing.T) string {
	t.Helper()
	h := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(h, 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBackupListIsReadOnlySkipsBadManifestsAndSymlinks(t *testing.T) {
	home := newHome(t)
	root := filepath.Join(home, BackupRootRel)
	good := filepath.Join(root, id1)
	write(t, filepath.Join(home, ".codex/config.toml"), "current\n")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(good, "files/1"), "AM-SECRET-backup-content\n")
	write(t, filepath.Join(good, "manifest"), "am-baseline-backup 1\nid "+id1+"\nplan_rev rev1\nfile 1 1 644 codex/config.toml\nfile 2 0 - claude-default/settings.json\n")
	badID := "20261024T120001Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c5"
	bad := filepath.Join(root, badID)
	if err := os.MkdirAll(filepath.Join(bad, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(bad, "manifest"), "am-baseline-backup 1\nid "+badID+"\nfile 1 1 600 /etc/passwd\n")
	if err := os.Symlink(good, filepath.Join(root, "20261024T120002Z-0f8b2c1e-3a4d-4b5c-8d6e-7f8091a2b3c6")); err != nil {
		t.Fatal(err)
	}

	before := snapshot(t, home)
	out := runScript(t, home, RenderBackupListSh())
	if after := snapshot(t, home); !reflect.DeepEqual(after, before) {
		t.Fatal("listing must not write, delete, touch, or change file metadata")
	}
	if !strings.Contains(out, "AM_BK skipped 2\n") {
		t.Fatalf("bad manifest and symlink must be counted: %s", out)
	}
	if strings.Contains(out, "AM-SECRET") || strings.Contains(out, home) || strings.Contains(out, BackupRootRel) {
		t.Fatal(out)
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if !strings.HasPrefix(line, "AM_BK ") {
			t.Fatalf("unexpected output: %s", out)
		}
	}
	got, ok := ParseBackupList(out)
	want := BackupList{Backups: []BackupSummary{{BackupID: id1, CreatedAt: "2026-10-24T12:00:00Z", Files: []BackupFile{
		{File: "codex/config.toml", Restore: "overwrite"},
		{File: "claude-default/settings.json", Restore: "delete"},
	}}}, Skipped: 2}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, ok)
	}
}

func TestBackupListRefusesASymlinkedBackupRootWithoutFollowingIt(t *testing.T) {
	home := newHome(t)
	outside := home + ".outside"
	write(t, filepath.Join(outside, id1, "manifest"), "am-baseline-backup 1\n")
	if err := os.MkdirAll(filepath.Join(home, ".config/agents-manager"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, BackupRootRel)); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, home)
	out := runScript(t, home, RenderBackupListSh())
	if !reflect.DeepEqual(snapshot(t, home), before) || strings.Contains(out, outside) {
		t.Fatal(out)
	}
	got, ok := ParseBackupList(out)
	if !ok || got.Skipped != 1 || len(got.Backups) != 0 {
		t.Fatalf("%+v %v", got, ok)
	}
}

func TestBackupListOnAFreshHomeIsEmpty(t *testing.T) {
	out := runScript(t, newHome(t), RenderBackupListSh())
	got, ok := ParseBackupList(out)
	if !ok || got.Skipped != 0 || got.Backups == nil || len(got.Backups) != 0 {
		t.Fatalf("%q %+v %v", out, got, ok)
	}
}
