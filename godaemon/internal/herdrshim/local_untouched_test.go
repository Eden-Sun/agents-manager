//go:build unix

package herdrshim

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestRefreshAllLeavesAnIdenticalShimOnItsInodeAndMtime(t *testing.T) {
	data := t.TempDir()
	bin := seedTestBotBin(t, data, "b1")
	for _, sh := range Shims() {
		writeTestShim(t, filepath.Join(bin, sh.Name), sh.Content, 0o755)
	}
	past := time.Unix(1_700_000_000, 0)
	paths := map[string]string{}
	for _, sh := range Shims() {
		p := filepath.Join(bin, sh.Name)
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
		paths[sh.Name] = p
	}
	before := map[string]uint64{}
	for name, p := range paths {
		before[name] = inodeOf(t, p)
	}
	got := RefreshAll(context.Background(), localfs.New(), data)
	if len(got.Changed) != 0 || len(got.Failed) != 0 {
		t.Fatalf("identical shims must not be rewritten, got %+v", got)
	}
	for name, p := range paths {
		if ino := inodeOf(t, p); ino != before[name] {
			t.Errorf("%s was replaced (inode %d -> %d) although its content already matched", name, before[name], ino)
		}
		if mt := time.Unix(0, mtimeNs(t, p)); !mt.Equal(past) {
			t.Errorf("%s mtime moved to %v", name, mt)
		}
	}
}

func inodeOf(t *testing.T, path string) uint64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Sys().(*syscall.Stat_t).Ino
}

func mtimeNs(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.ModTime().UnixNano()
}
