package bottrash

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func junction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s %s: %v %s", link, target, err, out)
	}
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, p string, data []byte) {
	t.Helper()
	mkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPathsThroughAJunctionInTheDataDirAreRefusedAndPrefixIgnoresCase(t *testing.T) {
	data := t.TempDir()
	outside := t.TempDir()
	mkdir(t, filepath.Join(data, "plain"))
	junction(t, filepath.Join(data, "sub"), outside)

	if _, _, err := pathParent(data, filepath.Join(data, "sub", "x"), false); err == nil {
		t.Fatal("accepted a path through a junction")
	}
	if _, _, err := pathParent(strings.ToUpper(data), filepath.Join(data, "sub", "x"), false); err == nil {
		t.Fatal("accepted a junction path under a differently cased data dir")
	}
	parent, name, err := pathParent(strings.ToUpper(data), filepath.Join(data, "plain", "x"), false)
	if err != nil || name != "x" || !strings.EqualFold(parent, filepath.Join(data, "plain")) {
		t.Fatalf("parent = %q, name = %q, err = %v", parent, name, err)
	}
	if !isSymlinkPath(filepath.Join(data, "sub")) || isSymlinkPath(filepath.Join(data, "plain")) {
		t.Fatal("isSymlinkPath did not classify the junction")
	}
}

func TestAJunctionEntryInTheTrashIsListedAndCollectedWithoutTouchingItsTarget(t *testing.T) {
	data := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(outside, "keep"), []byte("keep"))
	mkdir(t, Root(data))
	junction(t, filepath.Join(Root(data), "bot1.100"), outside)

	if got := Entries(data); len(got) != 1 || got[0].MS != 100 {
		t.Fatalf("entries = %+v", got)
	}
	if _, ok := Latest(data, "bot1", ""); !ok {
		t.Fatal("Latest did not see the junction entry")
	}
	if expired, _ := GCWithCap(data, 0, MaxBytes, KnownIn(data)); expired != 1 {
		t.Fatalf("expired = %d, want 1", expired)
	}
	if got := Entries(data); len(got) != 0 {
		t.Fatalf("entries after GC = %+v", got)
	}
	if b, err := os.ReadFile(filepath.Join(outside, "keep")); err != nil || string(b) != "keep" {
		t.Fatalf("junction target was touched: %q, %v", b, err)
	}
}
