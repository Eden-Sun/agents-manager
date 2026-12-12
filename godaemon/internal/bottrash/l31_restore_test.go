//go:build unix

package bottrash

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRestoringAShareWorkspaceLeavesAnExistingDirectoryAndTheTrashIntact(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "shared-bots", "b", "workspace")
	mkdir(t, dir)
	write(t, filepath.Join(dir, "archived.txt"), []byte("archived workspace"))
	archived := moveIn(t, data, "b", ShareWorkspace, dir)

	mkdir(t, dir)
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if from, restored, err := RestoreKind(data, "b", ShareWorkspace, dir); err != nil || restored || from != "" {
		t.Fatalf("restore = %q, %v, %v", from, restored, err)
	}
	after, err := os.Stat(dir)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("original directory was replaced: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("original directory changed: %v, %v", entries, err)
	}
	if got, err := os.ReadFile(filepath.Join(archived, "archived.txt")); err != nil || string(got) != "archived workspace" {
		t.Fatalf("archived file = %q, %v", got, err)
	}
	if got, ok := Latest(data, "b", ShareWorkspace); !ok || got != archived {
		t.Fatalf("workspace in trash = %q, %v", got, ok)
	}
}
