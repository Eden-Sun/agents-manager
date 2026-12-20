//go:build !windows

package appdir

import (
	"os/user"
	"path/filepath"
	"testing"
)

func TestDefaultDirUnderConfigHome(t *testing.T) {
	t.Setenv("HOME", "/tmp/am-test-home")
	want := filepath.Join("/tmp/am-test-home", ".config", "agents-manager")
	if got := DefaultDir(); got != want {
		t.Fatalf("DefaultDir() = %q, want %q", got, want)
	}
	dir, err := Dir()
	if err != nil || dir != want {
		t.Fatalf("Dir() = %q, %v; want %q", dir, err, want)
	}
}

func TestDirFallsBackToCurrentUserWhenHomeUnset(t *testing.T) {
	account, err := user.Current()
	if err != nil || account.HomeDir == "" {
		t.Skipf("no current user home: %v", err)
	}
	t.Setenv("HOME", "")
	want := filepath.Join(account.HomeDir, ".config", "agents-manager")
	dir, err := Dir()
	if err != nil || dir != want {
		t.Fatalf("Dir() with HOME unset = %q, %v; want %q", dir, err, want)
	}
}
