package db

import (
	"database/sql"
	"testing"
)

func TestStartupBackfillReadsRejectBlobLikeSqlx(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	for _, stmt := range []string{
		"INSERT INTO bot_reads(bot_id,read_at,message_id) VALUES('a',X'323032362D30312D30315430303A30303A30305A','')",
		"DELETE FROM release_triage_migrations",
		"INSERT INTO release_triage(kind,version,status,issue_numbers_json,created_at,updated_at) VALUES('k','v','pending',X'5B5D','t','t')",
	} {
		if err := apiExec(t, cs, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for name, fn := range map[string]func(*sql.Tx) error{
		"normalizeReadMarks":   func(tx *sql.Tx) error { return normalizeReadMarks(ctx, tx) },
		"backfillIssueCreates": func(tx *sql.Tx) error { return backfillIssueCreates(ctx, tx) },
	} {
		tx, err := cs.conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		mustDecodeFail(t, fn(tx), name)
		_ = tx.Rollback()
	}
}

func TestMuseStartRunsToPruneRejectsBadUTF8RunID(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	if err := cs.Write(ctx, func(q CoreConn) error {
		run := NewRun("old", "a", "stopped", "2000-01-01T00:00:00.000Z")
		if err := Insert(ctx, q, &run); err != nil {
			return err
		}
		_, err := execN(ctx, q, "UPDATE runs SET id=CAST(X'FF' AS TEXT) WHERE id='old'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mustDecodeFail(t, cs.Read(func(q CoreConn) error { _, err := MuseStartRunsToPrune(ctx, q, "a", "", false); return err }), "MuseStartRunsToPrune")
}

func TestStrictNullColumnsFollowSqlxOption(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	if err := cs.Read(func(q CoreConn) error {
		var s sql.NullString
		var n sql.NullInt64
		if _, err := scanOne(ctx, q, "SELECT NULL, NULL", nil, StrictDests(&s, &n)...); err != nil || s.Valid || n.Valid {
			t.Fatalf("NULL = %+v %+v (%v), want invalid", s, n, err)
		}
		if _, err := scanOne(ctx, q, "SELECT 'x', 7", nil, StrictDests(&s, &n)...); err != nil || s != (sql.NullString{String: "x", Valid: true}) || n != (sql.NullInt64{Int64: 7, Valid: true}) {
			t.Fatalf("values = %+v %+v (%v)", s, n, err)
		}
		_, err := scanOne(ctx, q, "SELECT X'78', 7", nil, StrictDests(&s, &n)...)
		mustDecodeFail(t, err, "NullString from BLOB")
		_, err = scanOne(ctx, q, "SELECT 'x', '7'", nil, StrictDests(&s, &n)...)
		mustDecodeFail(t, err, "NullInt64 from TEXT")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
