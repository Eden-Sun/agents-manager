//go:build windows

package hook

import (
	"path/filepath"
	"testing"
)

func TestWindowsAppendPrivateFileCanBeLocked(t *testing.T) {
	dir := t.TempDir()
	f, err := appendPrivate(filepath.Join(dir, "hook-spool.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := lockFile(f); err != nil {
		t.Fatalf("lockFile on appendPrivate handle: %v", err)
	}
	if _, err := f.WriteString("x"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	lock, err := lockSpoolDir(dir)
	if err != nil {
		t.Fatalf("lockSpoolDir: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}
