package quota

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestSQLCacheLoadAllRejectsBlobAndBadUTF8LikeSqlx(t *testing.T) {
	ctx := context.Background()
	for _, lit := range []string{"X'7B7D'", "CAST(X'FF' AS TEXT)"} {
		conn, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, "CREATE TABLE quota_cache (key TEXT PRIMARY KEY, quota_json TEXT NOT NULL, updated_at TEXT NOT NULL)"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, "INSERT INTO quota_cache VALUES ('good','{}','t'), ('bad',"+lit+",'t')"); err != nil {
			t.Fatal(err)
		}
		if _, err := (SQLCache{DB: conn}).LoadAll(ctx); !errors.Is(err, db.ErrColumnDecode) {
			t.Fatalf("quota_json = %s: got %v, want ErrColumnDecode", lit, err)
		}
		_ = conn.Close()
	}
}
