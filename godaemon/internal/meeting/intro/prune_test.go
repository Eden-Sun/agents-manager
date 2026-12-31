package intro

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheMakersOfOneFolderDoNotPruneEachOther(t *testing.T) {
	dir := t.TempDir()
	makers := []*Maker{{Dir: dir}, {Dir: dir, Prefix: "cue-"}, {Dir: dir, Prefix: "line-"}, {Dir: dir, Prefix: "again-"}}
	var paths []string
	for _, m := range makers {
		p := m.path("fake")
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, filepath.Clean(p))
	}
	for i, m := range makers {
		m.prune(map[string]bool{paths[i]: true})
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
}
