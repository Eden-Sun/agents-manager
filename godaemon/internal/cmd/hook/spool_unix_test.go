//go:build unix

package hook

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestAFailedDroppedCounterWriteKeepsTheOldCount(t *testing.T) {
	if dir := os.Getenv("AGM_HOOK_BUMP_DROPPED_DIR"); dir != "" {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 0, Max: 0}); err != nil {
			t.Fatal(err)
		}
		bumpDropped(dir, 2)
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, spoolDropped)
	if err := os.WriteFile(path, []byte("5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAFailedDroppedCounterWriteKeepsTheOldCount$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AGM_HOOK_BUMP_DROPPED_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := readFile(t, path); got != "5\n" {
		t.Errorf("寫不進新計數時舊計數要留著，got %q", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("暫存檔要清掉：%s", e.Name())
		}
	}
}
