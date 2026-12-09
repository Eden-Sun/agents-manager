//go:build unix

package hosts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsurePrivateDirCreates0700AndRejectsLooseOrSymlinkedDirs(t *testing.T) {
	base := t.TempDir()
	fresh := filepath.Join(base, "fresh")
	if err := EnsurePrivateDir(fresh); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(fresh)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %v err=%v", fi.Mode().Perm(), err)
	}
	if err := EnsurePrivateDir(fresh); err != nil {
		t.Fatal("second call on an owned 0700 dir must pass")
	}

	loose := filepath.Join(base, "loose")
	if err := os.Mkdir(loose, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(loose); err == nil || !strings.Contains(err.Error(), "不安全的 ssh 控制目錄") {
		t.Fatalf("loose dir: %v", err)
	}
	if fi, _ := os.Lstat(loose); fi.Mode().Perm() != 0o777 {
		t.Fatal("a pre-existing foreign directory must not be chmodded")
	}

	link := filepath.Join(base, "link")
	if err := os.Symlink(fresh, link); err != nil {
		t.Fatal(err)
	}
	if EnsurePrivateDir(link) == nil {
		t.Fatal("symlink must be refused")
	}

	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if EnsurePrivateDir(file) == nil {
		t.Fatal("regular file must be refused")
	}
}
