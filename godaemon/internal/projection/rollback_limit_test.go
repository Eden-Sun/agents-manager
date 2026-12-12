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
	cancel context.CancelFunc
	lock   io.Closer
	ready  chan struct{}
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
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("original error: %v", err)
		}
	case <-time.After(3 * time.Second):
		if locked.lock != nil {
			_ = locked.lock.Close()
		}
		<-done
		t.Fatal("rollback did not finish within its limit")
	}
	if locked.lock == nil {
		t.Fatal("the lock was not acquired")
	}
	if err := locked.lock.Close(); err != nil {
		t.Fatal(err)
	}
}
