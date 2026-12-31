//go:build unix

package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func statCalls(log, needle string) int {
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if strings.Contains(line, needle) {
			n++
		}
	}
	return n
}

func TestRemoteListBSDDialectWhenGNUProbeFails(t *testing.T) {
	_, dir := box(t)
	must(t, os.WriteFile(filepath.Join(dir, "report.txt"), []byte("hello"), 0o644))
	out := runListBSD(t, dir, "", "", 1, 42, 1, 42, 1)
	if !strings.HasPrefix(out, "AM_OUTBOX_OK\n") {
		t.Fatalf("BSD dialect listing not served: %q", out)
	}
	entries, ok := ParseList(out, 0)
	if !ok || len(entries) != 1 || entries[0].Name != "report.txt" {
		t.Fatalf("entries = %+v ok=%v out=%q", entries, ok, out)
	}
	if entries[0].Version != "" || entries[0].VersionNs != "" {
		t.Fatalf("BSD dialect carried a version: %+v", entries[0])
	}
}

func TestRemoteListNeitherStatDialectIsAListingError(t *testing.T) {
	_, dir := box(t)
	must(t, os.WriteFile(filepath.Join(dir, "report.txt"), []byte("hello"), 0o644))
	bin := t.TempDir()
	writeExec(t, filepath.Join(bin, "stat"), "#!/bin/sh\nexit 1\n")
	out := shOut(t, ListScript(physical(t, dir), 0), "PATH="+bin+":"+os.Getenv("PATH"))
	if strings.Contains(out, "AM_OUTBOX_OK") {
		t.Fatalf("listing served without a working stat dialect: %q", out)
	}
	if _, ok := ParseList(out, 0); ok {
		t.Fatalf("ParseList accepted %q as a listing", out)
	}
}
