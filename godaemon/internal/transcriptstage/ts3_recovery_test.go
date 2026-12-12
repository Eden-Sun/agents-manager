//go:build unix

package transcriptstage

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func ts3Setup(t *testing.T, srcContent, destContent string) (string, string) {
	t.Helper()
	root := t.TempDir()
	srcDir := filepath.Join(root, "old", "projects", "key")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(srcDir, "sid.jsonl")
	if err := os.WriteFile(src, []byte(srcContent), 0o644); err != nil {
		t.Fatal(err)
	}
	destDir := filepath.Join(root, "new", "projects", "key")
	if destContent != "" {
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(destDir, "sid.jsonl"), []byte(destContent), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return src, destDir
}

func TestTS3StageFileCopyFailureLeavesDestinationAndNoTemp(t *testing.T) {
	src, destDir := ts3Setup(t, "private conversation and later turns", "private conversation")
	if err := os.Chmod(destDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(destDir, 0o700) })
	if _, err := StageFile(src, destDir, "sid.jsonl"); err == nil {
		t.Fatal("StageFile succeeded into a read-only dest dir, want copy failure")
	}
	got, err := os.ReadFile(filepath.Join(destDir, "sid.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "private conversation" {
		t.Fatalf("dest after failed copy = %q, want untouched", got)
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"sid.jsonl"}) {
		t.Fatalf("dest dir after failed copy = %v, want only sid.jsonl (no .stage-* temp)", names)
	}
}

func TestTS3ConcurrentFirstStagersBothSucceed(t *testing.T) {
	for round := 0; round < 10; round++ {
		src, destDir := ts3Setup(t, "private conversation", "")
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]error, 2)
		outcomes := make([]Outcome, 2)
		for i := range 2 {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				staged, err := StageFile(src, destDir, "sid.jsonl")
				outcomes[i] = staged.Outcome
				results[i] = err
			}(i)
		}
		close(start)
		wg.Wait()
		for i, err := range results {
			if err != nil {
				t.Fatalf("round %d stager %d error = %v (outcomes %v)", round, i, err, outcomes)
			}
		}
		got, err := os.ReadFile(filepath.Join(destDir, "sid.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "private conversation" {
			t.Fatalf("round %d dest = %q", round, got)
		}
		entries, err := os.ReadDir(destDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "sid.jsonl" {
			t.Fatalf("round %d dest dir has %d entries, want only sid.jsonl", round, len(entries))
		}
	}
}
