//go:build linux

package fsbound

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func nrSetup(t *testing.T, files map[string]string) (*os.File, string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, dir
}

func nrRead(t *testing.T, dir, name string) (string, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), true
}

func TestNoreplaceOrLinkFallsBackOnEINVALWhenTheNameIsFree(t *testing.T) {
	f, dir := nrSetup(t, map[string]string{"old": "payload"})
	if err := noreplaceOrLink(unix.EINVAL, FdOf(f), "old", "new"); err != nil {
		t.Fatal(err)
	}
	if got, ok := nrRead(t, dir, "new"); !ok || got != "payload" {
		t.Fatalf("new name: %q %v", got, ok)
	}
	if _, ok := nrRead(t, dir, "old"); ok {
		t.Fatal("old name must be gone after the fallback")
	}
}

func TestNoreplaceOrLinkFallsBackOnENOSYSWhenTheNameIsFree(t *testing.T) {
	f, dir := nrSetup(t, map[string]string{"old": "payload"})
	if err := noreplaceOrLink(unix.ENOSYS, FdOf(f), "old", "new"); err != nil {
		t.Fatal(err)
	}
	if got, ok := nrRead(t, dir, "new"); !ok || got != "payload" {
		t.Fatalf("new name: %q %v", got, ok)
	}
	if _, ok := nrRead(t, dir, "old"); ok {
		t.Fatal("old name must be gone after the fallback")
	}
}

func TestNoreplaceOrLinkOnEINVALRefusesAnExistingNameAndKeepsBothFiles(t *testing.T) {
	f, dir := nrSetup(t, map[string]string{"old": "payload", "new": "keep"})
	err := noreplaceOrLink(unix.EINVAL, FdOf(f), "old", "new")
	if !errors.Is(err, unix.EEXIST) {
		t.Fatalf("want EEXIST, got %v", err)
	}
	if got, _ := nrRead(t, dir, "old"); got != "payload" {
		t.Fatalf("old changed: %q", got)
	}
	if got, _ := nrRead(t, dir, "new"); got != "keep" {
		t.Fatalf("new changed: %q", got)
	}
}

func TestNoreplaceOrLinkReturnsOtherErrorsUnchanged(t *testing.T) {
	for _, in := range []error{unix.EEXIST, unix.EACCES} {
		f, dir := nrSetup(t, map[string]string{"old": "payload", "new": "keep"})
		if err := noreplaceOrLink(in, FdOf(f), "old", "new"); !errors.Is(err, in) {
			t.Fatalf("%v: want it returned unchanged, got %v", in, err)
		}
		if got, _ := nrRead(t, dir, "old"); got != "payload" {
			t.Fatalf("%v: old changed: %q", in, got)
		}
		if got, _ := nrRead(t, dir, "new"); got != "keep" {
			t.Fatalf("%v: new changed: %q", in, got)
		}
	}
}

func TestNoreplaceOrLinkWithNoErrorDoesNotLink(t *testing.T) {
	f, dir := nrSetup(t, map[string]string{"old": "payload"})
	if err := noreplaceOrLink(nil, FdOf(f), "old", "new"); err != nil {
		t.Fatal(err)
	}
	if _, ok := nrRead(t, dir, "new"); ok {
		t.Fatal("nil must not create the new name")
	}
	if got, _ := nrRead(t, dir, "old"); got != "payload" {
		t.Fatalf("old changed: %q", got)
	}
}

func TestRenameNoreplaceInRenamesOnceAndRefusesAnExistingName(t *testing.T) {
	f, dir := nrSetup(t, map[string]string{"old": "payload"})
	if err := RenameNoreplaceIn(f, "old", "new"); err != nil {
		t.Fatal(err)
	}
	if got, _ := nrRead(t, dir, "new"); got != "payload" {
		t.Fatalf("new name: %q", got)
	}
	if _, ok := nrRead(t, dir, "old"); ok {
		t.Fatal("old name must be gone")
	}
	if err := os.WriteFile(filepath.Join(dir, "again"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RenameNoreplaceIn(f, "again", "new"); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("want EEXIST, got %v", err)
	}
	if got, _ := nrRead(t, dir, "new"); got != "payload" {
		t.Fatalf("new changed: %q", got)
	}
}
