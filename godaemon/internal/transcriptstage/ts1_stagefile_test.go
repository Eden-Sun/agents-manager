//go:build unix

package transcriptstage

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func ts1Source(t *testing.T, content string) (string, string) {
	t.Helper()
	root := t.TempDir()
	srcDir := filepath.Join(root, "old", "projects", "key")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(srcDir, "sid.jsonl")
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return src, filepath.Join(root, "new", "projects", "key")
}

func ts1WriteDest(t *testing.T, destDir, content string) string {
	t.Helper()
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(destDir, "sid.jsonl")
	if err := os.WriteFile(dest, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dest
}

func ts1Names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
		if strings.Contains(e.Name(), ".stage-") {
			t.Fatalf("leftover staging temp in %s: %s", dir, e.Name())
		}
	}
	slices.Sort(names)
	return names
}

func ts1Content(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTS1StageFileCopiesWhenDestinationMissing(t *testing.T) {
	src, destDir := ts1Source(t, "private conversation")
	staged, err := StageFile(src, destDir, "sid.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if staged.Outcome != Copied || staged.SetAside != "" {
		t.Fatalf("staged = %+v, want Copied with no set-aside", staged)
	}
	if got := ts1Content(t, filepath.Join(destDir, "sid.jsonl")); got != "private conversation" {
		t.Fatalf("dest content = %q", got)
	}
	if names := ts1Names(t, destDir); !slices.Equal(names, []string{"sid.jsonl"}) {
		t.Fatalf("dest dir = %v, want only sid.jsonl", names)
	}
}

func TestTS1StageFileUnchangedWhenContentIdentical(t *testing.T) {
	src, destDir := ts1Source(t, "private conversation")
	ts1WriteDest(t, destDir, "private conversation")
	staged, err := StageFile(src, destDir, "sid.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if staged.Outcome != Unchanged {
		t.Fatalf("outcome = %v, want Unchanged", staged.Outcome)
	}
	if names := ts1Names(t, destDir); !slices.Equal(names, []string{"sid.jsonl"}) {
		t.Fatalf("dest dir = %v", names)
	}
}

func TestTS1StageFileUnchangedWhenSameFile(t *testing.T) {
	src, _ := ts1Source(t, "private conversation")
	staged, err := StageFile(src, filepath.Dir(src), "sid.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if staged.Outcome != Unchanged {
		t.Fatalf("outcome = %v, want Unchanged for the same file", staged.Outcome)
	}
	if got := ts1Content(t, src); got != "private conversation" {
		t.Fatalf("src content = %q", got)
	}
}

func TestTS1StageFileKeepsLongerDestinationWithSamePrefix(t *testing.T) {
	src, destDir := ts1Source(t, "private conversation")
	dest := ts1WriteDest(t, destDir, "private conversation and later turns")
	staged, err := StageFile(src, destDir, "sid.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if staged.Outcome != KeptLongerDestination {
		t.Fatalf("outcome = %v, want KeptLongerDestination", staged.Outcome)
	}
	if got := ts1Content(t, dest); got != "private conversation and later turns" {
		t.Fatalf("dest content = %q, want untouched", got)
	}
	if names := ts1Names(t, destDir); !slices.Equal(names, []string{"sid.jsonl"}) {
		t.Fatalf("dest dir = %v", names)
	}
}

func TestTS1StageFileReplacesWhenSourceLongerWithDestinationPrefix(t *testing.T) {
	src, destDir := ts1Source(t, "private conversation and later turns")
	dest := ts1WriteDest(t, destDir, "private conversation")
	staged, err := StageFile(src, destDir, "sid.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if staged.Outcome != Copied || staged.SetAside != "" {
		t.Fatalf("staged = %+v, want Copied with no set-aside", staged)
	}
	if got := ts1Content(t, dest); got != "private conversation and later turns" {
		t.Fatalf("dest content = %q, want source content", got)
	}
	if names := ts1Names(t, destDir); !slices.Equal(names, []string{"sid.jsonl"}) {
		t.Fatalf("dest dir = %v, want no leftover backup", names)
	}
}

func TestTS1StageFileDivergedWhenDestinationShorterAndDifferent(t *testing.T) {
	src, destDir := ts1Source(t, "source words that are considerably longer")
	dest := ts1WriteDest(t, destDir, "dest!")
	staged, err := StageFile(src, destDir, "sid.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if staged.Outcome != Diverged || staged.SetAside == "" {
		t.Fatalf("staged = %+v, want Diverged with set-aside", staged)
	}
	if got := ts1Content(t, staged.SetAside); got != "dest!" {
		t.Fatalf("set-aside content = %q, want the old short destination", got)
	}
	if got := ts1Content(t, dest); got != "source words that are considerably longer" {
		t.Fatalf("dest content = %q, want source content", got)
	}
	want := []string{"sid.jsonl", filepath.Base(staged.SetAside)}
	slices.Sort(want)
	if names := ts1Names(t, destDir); !slices.Equal(names, want) {
		t.Fatalf("dest dir = %v, want %v", names, want)
	}
}

func TestTS1StageFileDivergedWhenDestinationSameLengthDifferent(t *testing.T) {
	src, destDir := ts1Source(t, "aaaaaaaaaa")
	dest := ts1WriteDest(t, destDir, "bbbbbbbbbb")
	staged, err := StageFile(src, destDir, "sid.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if staged.Outcome != Diverged || staged.SetAside == "" {
		t.Fatalf("staged = %+v, want Diverged with set-aside", staged)
	}
	if got := ts1Content(t, staged.SetAside); got != "bbbbbbbbbb" {
		t.Fatalf("set-aside content = %q, want the old destination", got)
	}
	if got := ts1Content(t, dest); got != "aaaaaaaaaa" {
		t.Fatalf("dest content = %q, want source content", got)
	}
	want := []string{"sid.jsonl", filepath.Base(staged.SetAside)}
	slices.Sort(want)
	if names := ts1Names(t, destDir); !slices.Equal(names, want) {
		t.Fatalf("dest dir = %v, want %v", names, want)
	}
}

func TestTS1StageFileDivergedSetsAsideOldDestination(t *testing.T) {
	src, destDir := ts1Source(t, "source words")
	dest := ts1WriteDest(t, destDir, "destination words that diverged")
	staged, err := StageFile(src, destDir, "sid.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if staged.Outcome != Diverged {
		t.Fatalf("outcome = %v, want Diverged", staged.Outcome)
	}
	if staged.SetAside == "" || filepath.Dir(staged.SetAside) != destDir {
		t.Fatalf("SetAside = %q, want beside dest in %s", staged.SetAside, destDir)
	}
	if !strings.HasPrefix(filepath.Base(staged.SetAside), "sid.jsonl.replaced-") {
		t.Fatalf("SetAside name = %q, want sid.jsonl.replaced-...", staged.SetAside)
	}
	if got := ts1Content(t, staged.SetAside); got != "destination words that diverged" {
		t.Fatalf("set-aside content = %q", got)
	}
	if got := ts1Content(t, dest); got != "source words" {
		t.Fatalf("dest content = %q, want source content", got)
	}
	want := []string{"sid.jsonl", filepath.Base(staged.SetAside)}
	slices.Sort(want)
	if names := ts1Names(t, destDir); !slices.Equal(names, want) {
		t.Fatalf("dest dir = %v, want %v", names, want)
	}
}
