package relay

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestRelayReadsRejectBlobTextLikeSqlx(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	err := e.store.Read(func(q db.CoreConn) error {
		var s sql.NullString
		_, err := scanOne(e.ctx, q, "SELECT X'78'", nil, &s)
		return err
	})
	if !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("scanOne: %v, want ErrColumnDecode", err)
	}
	err = e.store.Read(func(q db.CoreConn) error {
		_, err := strings1(e.ctx, q, "SELECT CAST(X'FF' AS TEXT)")
		return err
	})
	if !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("strings1: %v, want ErrColumnDecode", err)
	}
	err = e.store.Read(func(q db.CoreConn) error {
		var s sql.NullString
		if _, err := scanOne(e.ctx, q, "SELECT NULL", nil, &s); err != nil || s.Valid {
			t.Fatalf("NULL = %+v, %v", s, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
