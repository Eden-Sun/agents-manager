package dbview

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestPaneReadsRejectBlobAndBadUTF8LikeSqlx(t *testing.T) {
	ctx := context.Background()
	_, ro := testdb.Fresh(t, `INSERT INTO pane_aliases (key, alias, updated_at) VALUES ('local/w1:p1', X'61', 't');
INSERT INTO panes (pane_id, host, kind, owned_by, scratch, orphaned, last_output_at, first_seen, last_seen, label) VALUES
  ('w1:p1', 'local', 'shell', 'none', 0, 0, 't', 't', 't', CAST(X'FF' AS TEXT));`)
	if _, err := Aliases(ctx, ro); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("alias stored as BLOB: %v, want ErrColumnDecode", err)
	}
	if _, err := Panes(ctx, ro, "WHERE host = ?", "local"); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("pane label with invalid UTF-8: %v, want ErrColumnDecode", err)
	}
	_, ok := testdb.Fresh(t, `INSERT INTO pane_aliases (key, alias, updated_at) VALUES ('local/w1:p1', 'a', 't');
INSERT INTO panes (pane_id, host, kind, owned_by, scratch, orphaned, last_output_at, first_seen, last_seen, label) VALUES
  ('w1:p1', 'local', 'shell', 'none', 0, 0, 't', 't', 't', NULL);`)
	if aliases, err := Aliases(ctx, ok); err != nil || aliases["local/w1:p1"] != "a" {
		t.Fatalf("decodable aliases = %v (%v)", aliases, err)
	}
	if panes, err := Panes(ctx, ok, "WHERE host = ?", "local"); err != nil || len(panes) != 1 || panes[0].Label != nil {
		t.Fatalf("decodable panes = %+v (%v)", panes, err)
	}
}
