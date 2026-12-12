package deploywait

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestSaveReloadsNilBlockersAsEmptyJSONArray(t *testing.T) {
	ctx := context.Background()
	s := Service{DataDir: t.TempDir(), FS: localfs.New()}
	w := Wait{
		ID: "wait-1", Owner: "test-owner", ApprovalID: "approval-1", Commit: "abcdef0",
		Since: "2026-01-01T00:00:00Z", LastAttemptAt: "2026-01-01T00:00:00Z",
		Phase: PhaseWaiting, SwapAnnouncedAt: map[string]string{},
	}
	s.save(ctx, &w)
	raw, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	restarted := Service{DataDir: s.DataDir, FS: s.FS}
	if err := restarted.Startup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := string(fields["blockers"]); got != "[]" {
		t.Errorf("persisted blockers = %q, want []", got)
	}
	if got := restarted.cur; got == nil || got.ID != w.ID || got.Blockers == nil || len(got.Blockers) != 0 {
		t.Fatalf("reloaded wait = %#v, want original wait with an empty blocker list", got)
	}
	if _, err := os.Stat(s.path()); err != nil {
		t.Fatal(err)
	}
}
