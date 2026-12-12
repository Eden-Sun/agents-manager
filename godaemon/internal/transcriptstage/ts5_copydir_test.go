//go:build unix

package transcriptstage

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ts5Companions(t *testing.T) (srcCompanion, destCompanion string, outsideFile string) {
	t.Helper()
	root := t.TempDir()
	srcCompanion = filepath.Join(root, "old", "projects", "key", "sid")
	destCompanion = filepath.Join(root, "new", "projects", "key", "sid")
	if err := os.MkdirAll(filepath.Join(srcCompanion, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcCompanion, "a.txt"), []byte("companion a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcCompanion, "sub", "b.txt"), []byte("companion b"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile = filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDir := filepath.Join(root, "outside-dir")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "c.txt"), []byte("outside dir secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(srcCompanion, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(srcCompanion, "dirlink")); err != nil {
		t.Fatal(err)
	}
	return srcCompanion, destCompanion, outsideFile
}

func TestTS5CopyDirPrivateCopiesFilesSkipsSymlinks(t *testing.T) {
	src, dest, outside := ts5Companions(t)
	if err := CopyDirPrivate(src, dest); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(dest, "a.txt"):        "companion a",
		filepath.Join(dest, "sub", "b.txt"): "companion b",
	} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q, want %q", path, got, want)
		}
	}
	for _, name := range []string{"link.txt", "dirlink", filepath.Join("dirlink", "c.txt")} {
		if _, err := os.Lstat(filepath.Join(dest, name)); !os.IsNotExist(err) {
			t.Fatalf("dest %s exists (err=%v), want symlink not copied", name, err)
		}
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside secret" {
		t.Fatalf("outside target = %q, %v", got, err)
	}
}

func TestTS5CopyDirPrivateDoesNotOverwriteExistingDestination(t *testing.T) {
	src, dest, _ := ts5Companions(t)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "a.txt"), []byte("already here"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CopyDirPrivate(src, dest); err == nil {
		t.Fatal("CopyDirPrivate succeeded over an existing dest file, want error")
	}
	got, err := os.ReadFile(filepath.Join(dest, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "already here" {
		t.Fatalf("dest a.txt = %q, want untouched", got)
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".stage-") {
			t.Fatalf("leftover temp %s in dest companion", e.Name())
		}
	}
}

func TestTS5SwitchIdentityCopiesCompanionsOnSuccess(t *testing.T) {
	_, destCompanion, _ := ts5Companions(t)
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(destCompanion))))
	src := filepath.Join(root, "old", "projects", "key", "sid.jsonl")
	if err := os.WriteFile(src, []byte("main conversation"), 0o644); err != nil {
		t.Fatal(err)
	}
	newProjects := filepath.Join(root, "new", "projects")
	stager := Stager{Allow: func(string) error { return nil }}
	if got := stager.SwitchIdentity("bot-a", src, newProjects); got != "" {
		t.Fatalf("SwitchIdentity = %q, want success", got)
	}
	for path, want := range map[string]string{
		filepath.Join(destCompanion, "a.txt"):        "companion a",
		filepath.Join(destCompanion, "sub", "b.txt"): "companion b",
	} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q, want %q", path, got, want)
		}
	}
	if got, err := os.ReadFile(filepath.Join(newProjects, "key", "sid.jsonl")); err != nil || string(got) != "main conversation" {
		t.Fatalf("main dest = %q, %v", got, err)
	}
}

func TestTS5SwitchIdentityStillSucceedsWhenCompanionCopyFails(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prev)
	root := t.TempDir()
	srcDir := filepath.Join(root, "old", "projects", "key")
	if err := os.MkdirAll(filepath.Join(srcDir, "sid"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(srcDir, "sid.jsonl")
	if err := os.WriteFile(src, []byte("main conversation"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sid", "a.txt"), []byte("companion a"), 0o644); err != nil {
		t.Fatal(err)
	}
	newProjects := filepath.Join(root, "new", "projects")
	destCompanion := filepath.Join(newProjects, "key", "sid")
	if err := os.MkdirAll(destCompanion, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destCompanion, "a.txt"), []byte("already here"), 0o644); err != nil {
		t.Fatal(err)
	}
	stager := Stager{Allow: func(string) error { return nil }}
	if got := stager.SwitchIdentity("bot-a", src, newProjects); got != "" {
		t.Fatalf("SwitchIdentity = %q, want success despite companion copy failure", got)
	}
	got, err := os.ReadFile(filepath.Join(newProjects, "key", "sid.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "main conversation" {
		t.Fatalf("main dest = %q", got)
	}
	if !strings.Contains(logBuf.String(), "附屬目錄複製失敗") {
		t.Fatalf("companion copy failure must be logged as warn, log = %q", logBuf.String())
	}
	if got, err := os.ReadFile(filepath.Join(destCompanion, "a.txt")); err != nil || string(got) != "already here" {
		t.Fatalf("existing dest companion = %q, %v, want untouched", got, err)
	}
}
