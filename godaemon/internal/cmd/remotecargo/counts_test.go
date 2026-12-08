package remotecargo

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestCountsParseFromTheScriptLine(t *testing.T) {
	t.Parallel()
	if a, w, ok := parseCounts("noise\nSLOTS\t2\t1\n"); !ok || a != 2 || w != 1 {
		t.Fatalf("parse = %d %d %v", a, w, ok)
	}
	if _, _, ok := parseCounts("SLOTS\tx\t1\n"); ok {
		t.Fatal("a non-number must not parse")
	}
	if _, _, ok := parseCounts(""); ok {
		t.Fatal("empty output must not parse")
	}
}

func lockedFile(t *testing.T, path string) *os.File {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestCountScriptCountsOnlyHeldLocks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	lockedFile(t, filepath.Join(root, ".slots", "1"))
	if err := os.WriteFile(filepath.Join(root, ".slots", "2"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lockedFile(t, filepath.Join(root, ".queue", "tok"))
	lockedFile(t, filepath.Join(root, ".queue", "tok.tmp.1"))
	code, out, errb, err := runOutputCounts(root)
	if err != nil || code != 0 {
		t.Fatalf("script: code=%d err=%v stderr=%s", code, err, errb)
	}
	a, w, ok := parseCounts(string(out))
	if !ok || a != 1 || w != 1 {
		t.Fatalf("counts = %d %d %v, out=%q", a, w, ok, out)
	}
}

func runOutputCounts(root string) (int, []byte, []byte, error) {
	return runOutput(osStarter{}, command{Name: "sh", Args: []string{"-c", countScript(root)}})
}
