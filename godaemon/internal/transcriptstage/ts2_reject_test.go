//go:build unix

package transcriptstage

import (
	"os"
	"path/filepath"
	"testing"
)

func ts2Setup(t *testing.T) (root, src, destDir string) {
	t.Helper()
	root = t.TempDir()
	srcDir := filepath.Join(root, "old", "projects", "key")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src = filepath.Join(srcDir, "sid.jsonl")
	if err := os.WriteFile(src, []byte("private conversation"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, src, filepath.Join(root, "new", "projects", "key")
}

func ts2MustErr(t *testing.T, src, destDir string) {
	t.Helper()
	if _, err := StageFile(src, destDir, "sid.jsonl"); err == nil {
		t.Fatalf("StageFile(%s) succeeded, want rejection", src)
	}
	if _, err := os.Stat(filepath.Join(destDir, "sid.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("dest appeared despite rejection (stat err = %v)", err)
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(destDir)))
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Fatalf("new identity root was created despite rejection (stat err = %v)", err)
	}
}

func TestTS2StageFileRejectsHardLinkedSource(t *testing.T) {
	root, src, destDir := ts2Setup(t)
	if err := os.Link(src, filepath.Join(root, "elsewhere.jsonl")); err != nil {
		t.Fatal(err)
	}
	if IsClaudeTranscript(src) {
		t.Fatal("hard-linked source must not pass IsClaudeTranscript")
	}
	ts2MustErr(t, src, destDir)
}

func TestTS2StageFileRejectsHardLinkedDestination(t *testing.T) {
	root, src, destDir := ts2Setup(t)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret")
	if err := os.WriteFile(secret, []byte("private conversation"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(destDir, "sid.jsonl")
	if err := os.Link(secret, dest); err != nil {
		t.Fatal(err)
	}
	if _, err := StageFile(src, destDir, "sid.jsonl"); err == nil {
		t.Fatal("StageFile succeeded onto a hard-linked destination, want rejection")
	}
	if got, err := os.ReadFile(secret); err != nil || string(got) != "private conversation" {
		t.Fatalf("secret = %q, %v", got, err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "private conversation" {
		t.Fatalf("dest = %q, %v", got, err)
	}
}

func TestTS2StageFileRejectsProjectsRootSymlink(t *testing.T) {
	root, _, destDir := ts2Setup(t)
	alias := filepath.Join(root, "alias")
	if err := os.MkdirAll(alias, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "old", "projects"), filepath.Join(alias, "projects")); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(alias, "projects", "key", "sid.jsonl")
	if IsClaudeTranscript(src) {
		t.Fatal("source under a symlinked projects root must not pass IsClaudeTranscript")
	}
	ts2MustErr(t, src, destDir)
}

func TestTS2StageFileRejectsSourceCwdSymlink(t *testing.T) {
	root, _, destDir := ts2Setup(t)
	oldProjects := filepath.Join(root, "linkold", "projects")
	if err := os.MkdirAll(oldProjects, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "old", "projects", "key"), filepath.Join(oldProjects, "key")); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(oldProjects, "key", "sid.jsonl")
	if IsClaudeTranscript(src) {
		t.Fatal("source under a symlinked cwd dir must not pass IsClaudeTranscript")
	}
	ts2MustErr(t, src, destDir)
}

func TestTS2StageFileRejectsDestinationCwdSymlinkWithoutWritingThrough(t *testing.T) {
	root, src, _ := ts2Setup(t)
	projects := filepath.Join(root, "new", "projects")
	if err := os.MkdirAll(projects, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(projects, "key")); err != nil {
		t.Fatal(err)
	}
	if _, err := StageFile(src, filepath.Join(projects, "key"), "sid.jsonl"); err == nil {
		t.Fatal("StageFile succeeded through a symlinked destination cwd, want rejection")
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("outside dir gained files through the symlink: %v", entries)
	}
}

func TestTS2StageFileRejectsDotDotPath(t *testing.T) {
	root, _, destDir := ts2Setup(t)
	src := root + "/old/projects/key/../key/sid.jsonl"
	if IsClaudeTranscript(src) {
		t.Fatal("a path with .. must not pass IsClaudeTranscript")
	}
	ts2MustErr(t, src, destDir)
}

func TestTS2StageFileRejectsNonJSONLExtension(t *testing.T) {
	root, _, destDir := ts2Setup(t)
	src := filepath.Join(root, "old", "projects", "key", "sid.txt")
	if err := os.WriteFile(src, []byte("private conversation"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts2MustErr(t, src, destDir)
}
