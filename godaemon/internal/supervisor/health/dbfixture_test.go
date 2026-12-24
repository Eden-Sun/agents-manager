package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func healthShadowStore(t *testing.T) *db.CoreStore {
	t.Helper()
	return healthShadowStoreSeeded(t, "")
}

func healthShadowStoreSeeded(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, seed)
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type fakeWatch struct {
	store       *db.CoreStore
	clock       *portstest.FakeClock
	deadlines   DeadlineCache
	lock        *ctxLock
	liveness    string
	liveErr     error
	startErr    error
	inboxBroken bool
	starts      int
	events      []string
}

func newFakeWatch(s *db.CoreStore) *fakeWatch {
	return &fakeWatch{store: s, clock: portstest.NewFakeClock(ports.UnixMillis(1_800_000_000_000)), lock: newCtxLock()}
}

type ctxLock struct {
	sem chan struct{}
}

func newCtxLock() *ctxLock { return &ctxLock{sem: make(chan struct{}, 1)} }

func (l *ctxLock) Lock(ctx context.Context) (func(), error) {
	select {
	case l.sem <- struct{}{}:
		return func() { <-l.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *fakeWatch) runtime() WatchdogRuntime {
	return WatchdogRuntime{
		Clock:     f.clock,
		Deadlines: &f.deadlines,
		Liveness: func(context.Context, string) (string, error) {
			return f.liveness, f.liveErr
		},
		StartManager: func(context.Context, string) error {
			f.starts++
			return f.startErr
		},
		Emit: func(event string, _ map[string]any) {
			f.events = append(f.events, event)
		},
		Push: func(ctx context.Context, eventKey, kind string, payload map[string]any) (bool, error) {
			if f.inboxBroken {
				return false, errors.New("supervisor_inbox unreadable")
			}
			_, inserted, err := supervisorinbox.PushInbox(ctx, f.store, eventKey, kind, nil, nil, nil, payload)
			return inserted, err
		},
		Lock: f.lock,
	}
}

func setManager(t *testing.T, s *db.CoreStore, bot string) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE supervisors SET bot_id=?, desired_running=1, generation=1, status='' WHERE id=?", bot, store.SupervisorID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func mustSupervisor(t *testing.T, s *db.CoreStore) *store.Supervisor {
	t.Helper()
	sup, err := store.GetOrInit(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return sup
}

type inboxRow struct {
	key     string
	kind    string
	payload string
}

func inboxRows(t *testing.T, s *db.CoreStore, kind string) []inboxRow {
	t.Helper()
	var out []inboxRow
	if err := s.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(context.Background(), "SELECT event_key, kind, payload_json FROM supervisor_inbox WHERE kind=? ORDER BY rowid", kind)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var row inboxRow
			if err := r.Scan(&row.key, &row.kind, &row.payload); err != nil {
				return err
			}
			out = append(out, row)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}
