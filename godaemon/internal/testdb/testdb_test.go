package testdb

import (
	"context"

	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func TestFreshCopiesAreIsolated(t *testing.T) {
	t.Parallel()
	seeded, a := Fresh(t, "INSERT INTO agy_image_marks (turn_id, bot_id, host, conversation_id, state, created_at) VALUES ('t1','b','local','c','open','now');")
	other, b := Fresh(t, "")
	if seeded == other {
		t.Fatalf("both copies share %s", seeded)
	}
	var na, nb int
	var va int64
	if err := a.QueryRow("SELECT count(*) FROM agy_image_marks").Scan(&na); err != nil {
		t.Fatal(err)
	}
	if err := b.QueryRow("SELECT count(*) FROM agy_image_marks").Scan(&nb); err != nil {
		t.Fatal(err)
	}
	if err := b.QueryRow("PRAGMA user_version").Scan(&va); err != nil {
		t.Fatal(err)
	}
	if na != 1 || nb != 0 || va != schemaguard.PinnedVersion {
		t.Fatalf("seeded=%d other=%d user_version=%d", na, nb, va)
	}
}

func TestShadowStoreCopiesAreIsolated(t *testing.T) {
	t.Parallel()
	seed := "INSERT INTO agy_image_marks (turn_id, bot_id, host, conversation_id, state, created_at) VALUES ('t1','b','local','c','open','now');"
	a, pa := ShadowStore(t, seed)
	b, pb := ShadowStore(t, seed)
	if pa == pb {
		t.Fatalf("both copies share %s", pa)
	}
	ctx := db.WithWriteTxBudget(context.Background(), 0)
	if err := a.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "DELETE FROM agy_image_marks")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	count := func(s *db.CoreStore) (n int) {
		if err := s.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT count(*) FROM agy_image_marks")
			if err != nil {
				return err
			}
			defer rows.Close()
			rows.Next()
			return rows.Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if na, nb := count(a), count(b); na != 0 || nb != 1 {
		t.Fatalf("a=%d b=%d", na, nb)
	}
	_, pc := ShadowStore(t, seed)
	if pc == pa || pc == pb {
		t.Fatal("a later copy reused a path")
	}
}
