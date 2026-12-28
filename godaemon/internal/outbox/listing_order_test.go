//go:build unix

package outbox

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func sameSecondWindow() {
	next := time.Now().Truncate(time.Second).Add(time.Second + 100*time.Millisecond)
	time.Sleep(time.Until(next))
}

func versionNsOf(t *testing.T, dataDir string) string {
	t.Helper()
	l, ok := ListLocal(dataDir, "bot1", time.Now().Unix())
	if !ok || len(l.Files) != 1 {
		t.Fatalf("ListLocal = %v, %+v", ok, l.Files)
	}
	v, _ := l.Files[0]["version_ns"].(string)
	return v
}

func TestSameSecondOverwriteChangesVersionNs(t *testing.T) {
	dataDir, outboxDir := setup(t)
	path := filepath.Join(outboxDir, "report.txt")
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	write(t, path, "AAAA")
	if err := os.Chtimes(path, base.Add(100*time.Millisecond), base.Add(100*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	first := versionNsOf(t, dataDir)
	time.Sleep(20 * time.Millisecond)
	write(t, path, "BBBB")
	if err := os.Chtimes(path, base.Add(900*time.Millisecond), base.Add(900*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	second := versionNsOf(t, dataDir)
	if first == "" || second == "" || first == second {
		t.Fatalf("version_ns first=%q second=%q, want two distinct non-empty values", first, second)
	}
}

func TestSameSecondLandedTiesOrderByModifiedThenName(t *testing.T) {
	dataDir, outboxDir := setup(t)
	sameSecondWindow()
	now := time.Now()
	write(t, filepath.Join(outboxDir, "a.pdf"), "a")
	if err := os.Chtimes(filepath.Join(outboxDir, "a.pdf"), now.Add(-100*time.Second), now.Add(-100*time.Second)); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(outboxDir, "b.pdf"), "b")
	if err := os.Chtimes(filepath.Join(outboxDir, "b.pdf"), now.Add(-10*time.Second), now.Add(-10*time.Second)); err != nil {
		t.Fatal(err)
	}
	l, ok := ListLocal(dataDir, "bot1", time.Now().Unix())
	if !ok || len(l.Files) != 2 {
		t.Fatalf("ListLocal = %v, %+v", ok, l.Files)
	}
	if l.Files[0]["landed"] != l.Files[1]["landed"] {
		t.Fatalf("writes crossed a second boundary: landed %v vs %v", l.Files[0]["landed"], l.Files[1]["landed"])
	}
	if l.Files[0]["name"] != "b.pdf" || l.Files[1]["name"] != "a.pdf" {
		t.Fatalf("ListLocal order = %v, %v; want b.pdf then a.pdf (newer modified first on a landed tie)", l.Files[0]["name"], l.Files[1]["name"])
	}
	shared, ok := ScanChecked(mustOpen(t, dataDir))
	if !ok || len(shared) != 2 || shared[0].Name != "b.pdf" || shared[1].Name != "a.pdf" {
		t.Fatalf("ScanChecked order = %+v, want b.pdf then a.pdf", shared)
	}
}

func mustOpen(t *testing.T, dataDir string) *os.File {
	t.Helper()
	dir, exists, err := OpenShareDir(dataDir, "bot1")
	if err != nil || !exists {
		t.Fatalf("OpenShareDir = %v, %v", exists, err)
	}
	t.Cleanup(func() { dir.Close() })
	return dir
}

func TestFutureMtimeSameMtimeOverwriteChangesVersion(t *testing.T) {
	dataDir, outboxDir := setup(t)
	path := filepath.Join(outboxDir, "report.txt")
	future := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	write(t, path, "AAAA")
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	versionOf := func() string {
		l, ok := ListLocal(dataDir, "bot1", time.Now().Unix())
		if !ok || len(l.Files) != 1 {
			t.Fatalf("ListLocal = %v, %+v", ok, l.Files)
		}
		v, _ := l.Files[0]["version"].(string)
		return v
	}
	first := versionOf()
	time.Sleep(20 * time.Millisecond)
	write(t, path, "BBBB")
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	second := versionOf()
	if first == "" || second == "" || first == second {
		t.Fatalf("version first=%q second=%q, want two distinct non-empty values", first, second)
	}
}
