//go:build unix

package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func listWithStatShim(t *testing.T, fractional, failMeta bool) (out, log string) {
	t.Helper()
	_, dir := box(t)
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("aaa"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("bbbb"), 0o644))
	bin := t.TempDir()
	logPath := filepath.Join(bin, "stat.log")
	writeExec(t, filepath.Join(bin, "stat"), fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> "$AM_TEST_STAT_LOG"
case "$*" in
  *'%%.9'*) [ "%[1]t" = true ] || exit 1 ;;
esac
case "$*" in
  *'%%s'*'/dev/fd/3'*) [ "%[2]t" = true ] && exit 1 ;;
esac
exec /usr/bin/stat "$@"
`, fractional, failMeta))
	out = shOut(t, ListScript(physical(t, dir)), "PATH="+bin+":"+os.Getenv("PATH"), "AM_TEST_STAT_LOG="+logPath)
	raw, err := os.ReadFile(logPath)
	must(t, err)
	return out, string(raw)
}

func statCalls(log, needle string) int {
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if strings.Contains(line, needle) {
			n++
		}
	}
	return n
}

func TestRemoteListRejectedFractionalRunsOneMetadataCommandPerFile(t *testing.T) {
	out, log := listWithStatShim(t, false, false)
	if got := statCalls(log, "%s %Y %Z"); got != 2 {
		t.Fatalf("metadata commands = %d, want 2 (one per file)\n%s", got, log)
	}
	if got := statCalls(log, "%.9"); got != 1 {
		t.Fatalf("fractional probes = %d, want 1 per listing\n%s", got, log)
	}
	entries, ok := ParseList(out, 0)
	if !ok || len(entries) != 2 {
		t.Fatalf("entries = %+v ok=%v out=%q", entries, ok, out)
	}
	for _, e := range entries {
		if e.Version != "" || e.VersionNs != "" {
			t.Fatalf("second-precision host carried a version: %+v", e)
		}
	}
}

func TestRemoteListFractionalProbedOnceAndUsedForEveryFile(t *testing.T) {
	out, log := listWithStatShim(t, true, false)
	if got := statCalls(log, "%s %Y %Z"); got != 2 {
		t.Fatalf("metadata commands = %d, want 2\n%s", got, log)
	}
	if got := statCalls(log, "-L -c %.9Y ."); got != 1 {
		t.Fatalf("fractional probes = %d, want 1\n%s", got, log)
	}
	entries, ok := ParseList(out, 0)
	if !ok || len(entries) != 2 {
		t.Fatalf("entries = %+v ok=%v", entries, ok)
	}
	for _, e := range entries {
		if e.Version == "" || e.VersionNs == "" {
			t.Fatalf("entry without version: %+v", e)
		}
	}
}

func TestRemoteListGenuineStatFailureIsNotRetried(t *testing.T) {
	out, log := listWithStatShim(t, true, true)
	if got := statCalls(log, "%s %Y %Z"); got != 2 {
		t.Fatalf("metadata commands = %d, want 1 per file\n%s", got, log)
	}
	if strings.Contains(out, "\t") {
		t.Fatalf("failed stat should skip the file as before, got %q", out)
	}
}
