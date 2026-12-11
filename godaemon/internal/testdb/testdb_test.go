package testdb

import (
	"context"
	"database/sql"
	"path/filepath"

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

func shadowMarks(t *testing.T, s *db.CoreStore) []string {
	t.Helper()
	var out []string
	ctx := context.Background()
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT turn_id FROM agy_image_marks ORDER BY turn_id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestShadowStoreRunsTheSeedForEveryCopy(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "counter.db")
	seed := "ATTACH '" + counter + "' AS c; CREATE TABLE IF NOT EXISTS c.n(v INTEGER); INSERT INTO c.n VALUES(1); INSERT INTO agy_image_marks (turn_id, bot_id, host, conversation_id, state, created_at) SELECT count(*),'b','local','c','open','now' FROM c.n; DETACH c;"
	first, _ := ShadowStore(t, seed)
	second, _ := ShadowStore(t, seed)
	if a, b := shadowMarks(t, first), shadowMarks(t, second); len(a) != 1 || len(b) != 1 || a[0] != "1" || b[0] != "2" {
		t.Fatalf("each copy must run the seed itself: first=%v second=%v", a, b)
	}
}

func TestShadowStoreRetriesAFailedSeed(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "source.db")
	seed := "ATTACH '" + source + "' AS s; INSERT INTO agy_image_marks (turn_id, bot_id, host, conversation_id, state, created_at) SELECT v,'b','local','c','open','now' FROM s.src; DETACH s;"
	if _, _, err := openShadow(t, seed); err == nil {
		t.Fatal("a seed reading a missing table must fail")
	}
	fix, err := sql.Open("sqlite", "file:"+source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fix.Exec("CREATE TABLE src(v TEXT); INSERT INTO src VALUES('repaired')"); err != nil {
		t.Fatal(err)
	}
	if err := fix.Close(); err != nil {
		t.Fatal(err)
	}
	store, _, err := openShadow(t, seed)
	if err != nil {
		t.Fatalf("the same seed must be retried once its source exists: %v", err)
	}
	if got := shadowMarks(t, store); len(got) != 1 || got[0] != "repaired" {
		t.Fatalf("marks=%v", got)
	}
}
