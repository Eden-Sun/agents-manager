package queue

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestQueueReadsRejectUndecodableColumnsLikeSqlx(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, bad := range []string{"X'323032362D30312D3031'", "CAST(X'FF' AS TEXT)"} {
		e.exec("UPDATE turns SET next_flush_at=" + bad)
		if _, err := e.s.PendingRetries(ctx); !errors.Is(err, db.ErrColumnDecode) {
			t.Fatalf("next_flush_at %s: %v, want ErrColumnDecode", bad, err)
		}
	}
	e.exec("UPDATE turns SET next_flush_at=NULL")
	if pending, err := e.s.PendingRetries(ctx); err != nil || len(pending) != 1 || pending[0].Bot != "b" {
		t.Fatal(pending, err)
	}

	read := func(fn func(q db.CoreConn) error) error { return e.s.d.Store.Read(fn) }
	for _, bad := range []string{"SELECT X'71'", "SELECT CAST(X'FF' AS TEXT)"} {
		if err := read(func(q db.CoreConn) error { _, err := queryStrings(ctx, q, 1, bad); return err }); !errors.Is(err, db.ErrColumnDecode) {
			t.Fatalf("queryStrings %s: %v, want ErrColumnDecode", bad, err)
		}
	}
	if err := read(func(q db.CoreConn) error { _, err := queryBool(ctx, q, "SELECT '1'"); return err }); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("queryBool of TEXT: %v, want ErrColumnDecode", err)
	}
	for stmt, want := range map[string]bool{"SELECT 1": true, "SELECT 0": false, "SELECT 1 WHERE 0": false} {
		var got bool
		if err := read(func(q db.CoreConn) (err error) { got, err = queryBool(ctx, q, stmt); return err }); err != nil || got != want {
			t.Fatalf("queryBool %s = %v %v, want %v", stmt, got, err, want)
		}
	}
}
