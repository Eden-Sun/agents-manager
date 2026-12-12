package changelogtext

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type unrelatedReadFailure struct {
	ports.LocalFS
	path   string
	failed bool
}

func (f *unrelatedReadFailure) ReadFile(ctx context.Context, path string, n int64) ([]byte, error) {
	if path == f.path && !f.failed {
		f.failed = true
		return nil, errors.New("temporary read failure")
	}
	return f.LocalFS.ReadFile(ctx, path, n)
}

func TestRecoveryRetriesAfterNewWorkStartsWithoutInterruptingIt(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		oldFP := oldBusy(b)
		b.seed("codex", notes)
		b.set(func(c *config.ChangelogTranslateCfg) { c.MaxInFlight = 3 })
		unrelated := filepath.Join(b.svc.store().hot(), "!unrelated.json")
		if err := os.WriteFile(unrelated, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		disk := &unrelatedReadFailure{LocalFS: b.svc.Files, path: unrelated}
		b.svc.Files = disk
		release := make(chan struct{})
		b.script(waitsFor(release))
		q := Query{Kind: "codex", Host: "local", From: "2.1.3", To: "2.1.5"}
		started := b.post(q)
		synctest.Wait()
		if !disk.failed || b.svc.settled || started.Status != "in_flight" || b.onDisk(oldFP).last().State != stateInFlight {
			t.Fatalf("first request=%s failed=%v settled=%v", started.raw, disk.failed, b.svc.settled)
		}
		b.wantSent(2, "old and new work")
		old := b.get(whole)
		if old.failure() != "interrupted//restart" || !b.svc.settled || b.onDisk(oldFP).last().State != stateInterrupted {
			t.Fatalf("old work=%s settled=%v", old.raw, b.svc.settled)
		}
		if got := b.get(q); got.Status != "in_flight" || b.onDisk(started.Fingerprint).last().State != stateInFlight {
			t.Fatalf("new work was interrupted: %s", got.raw)
		}
		close(release)
		synctest.Wait()
		if got := b.get(q); got.Status != "completed" {
			t.Fatalf("new work did not complete: %s", got.raw)
		}
		b.wantSent(2, "recovery did not resend")
	})
}
