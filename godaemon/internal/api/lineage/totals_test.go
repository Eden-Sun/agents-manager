package lineage

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
)

func TestSessionTotalsGoToTheSharedStoreSoTheNextRefreshDoesNotResync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	line := `{"timestamp":"2026-11-21 10:00:00z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":9},"last_token_usage":{"input_tokens":3},"model_context_window":100}}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	store := promptcache.New(portstest.NewFakeClock(0))
	ctx := context.Background()
	found := false
	resolve := func(context.Context) (string, bool) { return path, found }
	store.RefreshLocal(ctx, localfs.New(), "run", "sess", resolve)
	SetSessionTotals(store)
	t.Cleanup(func() { SetSessionTotals(nil) })
	total, _, ok := promptcache.ReadRolloutTokens(context.Background(), localfs.New(), path)
	if !ok {
		t.Fatal("rollout")
	}
	recordSessionTotal("sess", total)
	found = true
	if changed, totals := store.RefreshLocal(ctx, localfs.New(), "run", "sess", resolve); !changed || totals != nil {
		t.Fatal(changed, totals)
	}
}
