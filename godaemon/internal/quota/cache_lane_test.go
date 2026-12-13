package quota

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func cacheRows(t *testing.T, conn *sql.DB, key string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow("SELECT count(*) FROM quota_cache WHERE key = ?", key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func holdWriteLane(t *testing.T, conn *sql.DB) func() {
	t.Helper()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- db.WithWriteTx(context.Background(), conn, func(*sql.Tx) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	return func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func TestCacheWritesQueueBehindTheWriteLane(t *testing.T) {
	conn := openQuotaDB(t, filepath.Join(t.TempDir(), "quota.sqlite3"))
	conn.SetMaxOpenConns(db.LiveMaxConns)
	cache := SQLCache{DB: conn}
	ctx := t.Context()
	if err := cache.Save(ctx, "gone", "{}", "2026-12-13T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		key   string
		write func() error
		want  int
	}{
		{"save", "k", func() error { return cache.Save(ctx, "k", "{}", "2026-12-13T00:00:01Z") }, 1},
		{"delete", "gone", func() error { return cache.Delete(ctx, "gone") }, 0},
	} {
		release := holdWriteLane(t, conn)
		before := cacheRows(t, conn, tc.key)
		wrote := make(chan error, 1)
		go func() { wrote <- tc.write() }()
		select {
		case err := <-wrote:
			release()
			t.Fatalf("%s reached the database while another writer held the write lane (err=%v)", tc.name, err)
		case <-time.After(150 * time.Millisecond):
		}
		if got := cacheRows(t, conn, tc.key); got != before {
			release()
			t.Fatalf("%s changed quota_cache while the write lane was held", tc.name)
		}
		release()
		if err := <-wrote; err != nil {
			t.Fatalf("%s after the lane freed: %v", tc.name, err)
		}
		if got := cacheRows(t, conn, tc.key); got != tc.want {
			t.Fatalf("%s: want %d rows for %q, got %d", tc.name, tc.want, tc.key, got)
		}
	}
}
