//go:build unix

package transcriptstage

import (
	"os"
	"path/filepath"
	"testing"
)

func ts4Source(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	srcDir := filepath.Join(root, "old", "projects", "key")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(srcDir, "sid.jsonl")
	if err := os.WriteFile(src, []byte("private conversation"), 0o644); err != nil {
		t.Fatal(err)
	}
	return src, filepath.Join(root, "new")
}

func ts4Mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestTS4StageCreatesMissingDirs0700AndFile0600(t *testing.T) {
	src, config := ts4Source(t)
	destDir := filepath.Join(config, "projects", "key")
	if _, err := StageFile(src, destDir, "sid.jsonl"); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{config, filepath.Join(config, "projects"), destDir} {
		if got := ts4Mode(t, dir); got != 0o700 {
			t.Fatalf("created dir %s mode = %o, want 0700", dir, got)
		}
	}
	if got := ts4Mode(t, filepath.Join(destDir, "sid.jsonl")); got != 0o600 {
		t.Fatalf("staged file mode = %o, want 0600", got)
	}
}

func TestTS4StageLeavesExistingDirModesUnchanged(t *testing.T) {
	src, config := ts4Source(t)
	destDir := filepath.Join(config, "projects", "key")
	for _, dir := range []string{config, filepath.Join(config, "projects"), destDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := StageFile(src, destDir, "sid.jsonl"); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{config, filepath.Join(config, "projects"), destDir} {
		if got := ts4Mode(t, dir); got != 0o750 {
			t.Fatalf("existing dir %s mode = %o, want unchanged 0750", dir, got)
		}
	}
	if got := ts4Mode(t, filepath.Join(destDir, "sid.jsonl")); got != 0o600 {
		t.Fatalf("staged file mode = %o, want 0600", got)
	}
}
