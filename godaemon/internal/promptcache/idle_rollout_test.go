package promptcache

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type countingOpens struct {
	ports.LocalFS
	opens int
}

func (c *countingOpens) OpenFollow(ctx context.Context, path string) (ports.FileHandle, error) {
	c.opens++
	return c.LocalFS.OpenFollow(ctx, path)
}

func TestAnIdleRolloutWithNoTokenCountIsNotScannedBackwardsOnEverySweep(t *testing.T) {
	s, _ := newStore()
	ctx := context.Background()
	path := t.TempDir() + "/rollout-no-usage.jsonl"
	writeFile(t, path, `{"type":"session_meta"}`+"\n")
	found := func(context.Context) (string, bool) { return path, true }
	files := &countingOpens{LocalFS: localfs.New()}
	s.RefreshLocal(ctx, files, "run-idle", "sess", found)
	first := files.opens
	s.RefreshLocal(ctx, files, "run-idle", "sess", found)
	if got := files.opens - first; got != 1 {
		t.Fatalf("an unchanged rollout was opened %d times on the second sweep, want 1 (first sweep: %d)", got, first)
	}
	writeFile(t, path, `{"type":"session_meta"}`+"\n"+rollout)
	if changed, _ := s.RefreshLocal(ctx, files, "run-idle", "sess", found); !changed {
		t.Fatal("a token count appended later is still picked up")
	}
}
