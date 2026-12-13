//go:build unix

package preview

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func readDevScriptWithin(t *testing.T, dir string) (string, bool) {
	t.Helper()
	type result struct {
		dev string
		ok  bool
	}
	done := make(chan result, 1)
	go func() {
		dev, ok := readDevScript(dir)
		done <- result{dev, ok}
	}()
	select {
	case r := <-done:
		return r.dev, r.ok
	case <-time.After(5 * time.Second):
		t.Fatalf("readDevScript(%s) did not return", dir)
		return "", false
	}
}

func TestReadDevScriptRefusesFifoPackageJSON(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "package.json"), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if _, ok := readDevScriptWithin(t, dir); ok {
		t.Fatal("a FIFO package.json must not count as a dev script")
	}
}

func TestReadDevScriptRefusesDevicePackageJSON(t *testing.T) {
	if _, err := os.Stat("/dev/zero"); err != nil {
		t.Skip("no /dev/zero")
	}
	dir := t.TempDir()
	if err := os.Symlink("/dev/zero", filepath.Join(dir, "package.json")); err != nil {
		t.Fatal(err)
	}
	if _, ok := readDevScriptWithin(t, dir); ok {
		t.Fatal("a device package.json must not count as a dev script")
	}
}

func TestReadDevScriptRefusesOversizedPackageJSON(t *testing.T) {
	dir := t.TempDir()
	body := `{"scripts":{"dev":"vite"},"pad":"` + strings.Repeat("a", maxPackageJSONBytes) + `"}`
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readDevScriptWithin(t, dir); ok {
		t.Fatal("an oversized package.json must not be read")
	}
}

func TestReadDevScriptReadsRegularAndSymlinkedPackageJSON(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte(`{"scripts":{"dev":"vite --port 5173"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "package.json")); err != nil {
		t.Fatal(err)
	}
	if dev, ok := readDevScriptWithin(t, dir); !ok || dev != "vite --port 5173" {
		t.Fatalf("got %q %v", dev, ok)
	}
}
