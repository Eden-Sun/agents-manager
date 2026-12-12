package projection

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

type lockedRollbackStore struct {
	*config.Store
	cancel    context.CancelFunc
	lock      io.Closer
	ready     chan struct{}
	remaining time.Duration
	undoErr   error
}

func (s *lockedRollbackStore) ChangeGuarded(ctx context.Context, edit func(*config.Config) error, guard func(config.Config) error) (config.Change, error) {
	change, err := s.Store.ChangeGuarded(ctx, edit, guard)
	if err != nil {
		return change, err
	}
	s.lock, err = localfs.New().LockExclusive(context.Background(), s.Store.Path()+".lock")
	close(s.ready)
	s.cancel()
	return change, err
}

func (s *lockedRollbackStore) Undo(ctx context.Context, change config.Change) error {
	if deadline, ok := ctx.Deadline(); ok && ctx.Err() == nil {
		s.remaining = time.Until(deadline)
	}
	s.undoErr = s.Store.Undo(ctx, change)
	return s.undoErr
}

func TestUndoWithHeldFileLockIsBounded(t *testing.T) {
	e, store := seeded(t, "b1")
	old := rollbackTimeout
	rollbackTimeout = 100 * time.Millisecond
	t.Cleanup(func() { rollbackTimeout = old })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	locked := &lockedRollbackStore{Store: store, cancel: cancel, ready: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- e.svc(locked).UpdateAndProject(ctx, func(c *config.Config) error {
			c.Projects[0].Label = "changed"
			return nil
		})
	}()
	select {
	case <-locked.ready:
	case err := <-done:
		t.Fatalf("change failed before taking the lock: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("change did not reach the lock")
	}
	select {
	case err := <-done:
		if locked.lock == nil {
			t.Fatal("the lock was not acquired")
		}
		if err := locked.lock.Close(); err != nil {
			t.Fatal(err)
		}
		if locked.remaining <= 0 || locked.remaining > rollbackTimeout || !errors.Is(locked.undoErr, context.DeadlineExceeded) {
			t.Fatalf("Undo remaining=%v error=%v", locked.remaining, locked.undoErr)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("original error: %v", err)
		}
		wantErr(t, Err(err), "還原也失敗，設定與資料庫可能不一致")
	case <-time.After(3 * time.Second):
		if locked.lock != nil {
			_ = locked.lock.Close()
		}
		<-done
		t.Fatal("rollback did not finish within its limit")
	}
	if got := mustGet(t, e.load()).Projects[0].Label; got != "changed" {
		t.Fatalf("config after failed undo: %q", got)
	}
	if got := e.liveProjects()[0].Label; got != "demo" {
		t.Fatalf("database after failed undo: %q", got)
	}
}

func TestRollbackFailureDoesNotReportThatNothingWasWritten(t *testing.T) {
	original := &ProjectionRefused{Detail: "projection refused"}
	err := Err(rollbackFailure{original: original, restore: context.DeadlineExceeded})
	wantErr(t, err, original.Detail, "還原也失敗，設定與資料庫可能不一致")
	if err.HTTPStatus() != 502 {
		t.Fatalf("rollback failure status: %d", err.HTTPStatus())
	}
}
