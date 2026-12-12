package localfs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

var _ ports.LocalFS = (*FS)(nil)

func TestOSFSConformance(t *testing.T) {
	portstest.RunLocalFSConformance(t, func(t *testing.T) portstest.LocalFSFixture {
		return portstest.LocalFSFixture{
			FS:      New(),
			Root:    t.TempDir(),
			Symlink: symlinkOS,
			Link:    os.Link,
			Mkfifo:  mkfifoOS,
			Mkdir:   func(p string) error { return os.Mkdir(p, 0o755) },
		}
	})
}

func TestOSFSIsLiveMode(t *testing.T) {
	if New().PortMode() != ports.ModeLive {
		t.Fatal("os-backed FS must report live mode")
	}
}

func TestLiveAppendLogFollowsExistingLogSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	log := filepath.Join(dir, "update.log")
	if err := os.WriteFile(target, []byte("existing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := symlinkOS(target, log); err != nil {
		t.Fatal(err)
	}
	if err := AppendLog(New(), log, "new\n"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "existing\nnew\n" {
		t.Fatalf("target = %q, error = %v", got, err)
	}
}

func TestAtomicWriteCollisionNeverDeletesExistingFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "x")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	next := seq.Load() + 1
	for i := range uint64(createAttempts) {
		decoy := filepath.Join(dir, decoyName("x", next+i))
		if err := os.WriteFile(decoy, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := New().WriteFileAtomic(context.Background(), target, []byte("new"), 0o600)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("err = %v, want ErrExist after all candidate names collided", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "original" {
		t.Fatalf("target changed on failed write: %q", got)
	}
	for i := range uint64(createAttempts) {
		b, err := os.ReadFile(filepath.Join(dir, decoyName("x", next+i)))
		if err != nil || string(b) != "keep" {
			t.Fatalf("decoy %d was removed or changed: %q, %v", i, b, err)
		}
	}
}

func TestAtomicWriteSkipsOneCollisionAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "y")
	next := seq.Load() + 1
	if err := os.WriteFile(filepath.Join(dir, decoyName("y", next)), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := New().WriteFileAtomic(context.Background(), target, []byte("v"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 2 {
		t.Fatalf("dir = %v, want decoy plus target only", names)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, decoyName("y", next))); string(b) != "keep" {
		t.Fatalf("decoy changed: %q", b)
	}
}

func TestAtomicWriteRefusedOnWindowsBeforeTouchingDisk(t *testing.T) {
	prev := currentGOOS
	currentGOOS = "windows"
	t.Cleanup(func() { currentGOOS = prev })
	dir := t.TempDir()
	err := New().WriteFileAtomic(context.Background(), filepath.Join(dir, "p"), []byte("secret"), 0o600)
	var pe *ports.PortError
	if !errors.As(err, &pe) || pe.Kind != ports.PortUnavailable || !strings.Contains(err.Error(), "unsupported_on_windows") {
		t.Fatalf("err = %v, want unsupported_on_windows", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("refused write still left files: %d", len(entries))
	}
}

func symlinkOS(target, link string) error {
	return os.Symlink(target, link)
}

func decoyName(name string, n uint64) string {
	return fmt.Sprintf(".%s.am-tmp.%d.%d", name, os.Getpid(), n)
}
