package localfs

import (
	"io"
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

func TestCanonicalizeResolvesJunctionsAndOpenRegularRefusesPathsThroughThem(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(real, "t.jsonl")
	if err := os.WriteFile(file, []byte("line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "jlink")
	junction(t, link, real)
	viaLink := filepath.Join(link, "t.jsonl")

	want, err := New().Canonicalize(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	got, err := New().Canonicalize(t.Context(), viaLink)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(got, want) || strings.Contains(strings.ToLower(got), `\jlink\`) {
		t.Fatalf("Canonicalize through a junction = %q, want %q", got, want)
	}
	if _, err := New().Canonicalize(t.Context(), filepath.Join(link, "missing")); err == nil {
		t.Fatal("Canonicalize of a missing path through a junction succeeded")
	}

	if _, err := OpenRegularFile(viaLink); err == nil {
		t.Fatal("OpenRegular through a junction succeeded, want error")
	}
	for _, p := range []string{file, filepath.ToSlash(file), strings.ToUpper(file), want} {
		f, err := OpenRegularFile(p)
		if err != nil {
			t.Fatalf("OpenRegular(%q): %v", p, err)
		}
		b, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil || string(b) != "line\n" {
			t.Fatalf("read %q = %q, %v", p, b, err)
		}
	}
}
