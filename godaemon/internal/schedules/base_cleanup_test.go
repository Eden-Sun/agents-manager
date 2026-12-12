package schedules

import (
	"context"
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type cleanupFakeCopies struct {
	store        *db.CoreStore
	cloneID      string
	cloneErr     error
	deleteBot    bool
	discarded    []string
	discardHosts []string
}

func (f *cleanupFakeCopies) CloneConversation(ctx context.Context, _ string, _ *string, _ string, _ *string) (string, error) {
	if f.deleteBot {
		_ = f.store.Write(ctx, func(q db.CoreConn) error {
			if _, err := q.ExecContext(ctx, "DELETE FROM runs WHERE bot_id = 'ag'"); err != nil {
				return err
			}
			_, err := q.ExecContext(ctx, "DELETE FROM bots WHERE id = 'ag'")
			return err
		})
	}
	return f.cloneID, f.cloneErr
}

func (f *cleanupFakeCopies) SweepCopies(context.Context, *string) (int, error) { return 0, nil }

func (f *cleanupFakeCopies) DiscardOrRegisterBase(ctx context.Context, host string, identity *string, botID, id string) {
	f.discarded = append(f.discarded, id)
	f.discardHosts = append(f.discardHosts, host)
	_ = f.store.Write(ctx, func(q db.CoreConn) error {
		return agycopy.RecordCopy(ctx, q, id, botID, host, identity, "base", nil)
	})
}

func newCleanupBase(t *testing.T, copies *cleanupFakeCopies) (*BaseService, *db.CoreStore) {
	t.Helper()
	_, store, _ := newRunner(t, fromBaseSeed)
	copies.store = store
	life := &fakeLife{store: store}
	b := NewBaseService(store, life, AgyBase{Copies: copies, Prompts: fakeAgy{}, Sessions: fakeAgy{}})
	exec(t, store, "INSERT INTO runs (id, bot_id, state, native_session_id, started_at, ended_at) VALUES (?,?,'stopped',?,?,?)",
		db.NewULID(), "ag", "sess-ag", "2026-09-14T00:00:00.000Z", "2026-09-14T00:01:00.000Z")
	return b, store
}

func TestLockLatestDiscardsTheCopyWhenRegistrationFails(t *testing.T) {
	copies := &cleanupFakeCopies{cloneID: "copy-1", deleteBot: true}
	b, _ := newCleanupBase(t, copies)
	if _, e := b.Lock(context.Background(), "ag", "user"); e == nil {
		t.Fatal("lock must fail when the snapshot write fails")
	}
	if len(copies.discarded) != 1 || copies.discarded[0] != "copy-1" {
		t.Fatalf("discarded = %v, want [copy-1]", copies.discarded)
	}
	if copies.discardHosts[0] != "local" {
		t.Fatalf("discard host = %q, want local", copies.discardHosts[0])
	}
}

func TestLockLatestRegistersAnOrphanedCopyAsBase(t *testing.T) {
	orphan := fmt.Errorf("clone died: %w", &agycopy.OrphanCopyError{ID: "orphan-1"})
	copies := &cleanupFakeCopies{cloneErr: orphan}
	b, store := newCleanupBase(t, copies)
	if _, e := b.Lock(context.Background(), "ag", "user"); e == nil {
		t.Fatal("lock must fail when the clone is abandoned")
	}
	if len(copies.discarded) != 1 || copies.discarded[0] != "orphan-1" {
		t.Fatalf("discarded = %v, want [orphan-1]", copies.discarded)
	}
	purpose := scalarStr(t, store, "SELECT purpose FROM agy_conversation_copies WHERE id = 'orphan-1'")
	if purpose != "base" {
		t.Fatalf("purpose = %q, want base so the sweep reclaims it", purpose)
	}
}
