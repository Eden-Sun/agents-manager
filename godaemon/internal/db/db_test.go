package db

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func makeDataDir(t *testing.T, userVersion int64) string {
	t.Helper()
	dir := t.TempDir()
	fresh, err := os.ReadFile("../schemaguard/fresh.sql")
	if err != nil {
		t.Fatal(err)
	}
	rw, err := sql.Open("sqlite", "file:"+Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	rw.SetMaxOpenConns(1)
	if _, err := rw.Exec(string(fresh)); err != nil {
		t.Fatalf("load fresh.sql: %v", err)
	}
	if _, err := rw.Exec(fmt.Sprintf("PRAGMA user_version = %d", userVersion)); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOpenAcceptsAFreshDatabase(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type = 'table'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("expected tables in the opened database")
	}
}

func TestOpenRefusesAMissingFileAndCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(dir); err == nil {
		t.Fatal("expected an error for a missing database")
	}
	if _, err := os.Stat(Path(dir)); !os.IsNotExist(err) {
		t.Fatalf("Open must not create the file, stat err = %v", err)
	}
}

func TestOpenRefusesAVersionMismatch(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion-1)
	_, err := Open(dir)
	if err == nil || !strings.Contains(err.Error(), "schema 版本") {
		t.Fatalf("expected a version refusal, got %v", err)
	}
}

func TestOpenRefusesSchemaDrift(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw, err := sql.Open("sqlite", "file:"+Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rw.Exec("DROP TABLE quota_cache"); err != nil {
		t.Fatal(err)
	}
	rw.Close()
	_, err = Open(dir)
	if err == nil || !strings.Contains(err.Error(), "schema drift") {
		t.Fatalf("expected a drift refusal, got %v", err)
	}
}

func TestWritesAreRejectedAndTheFileIsUnchanged(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	before := fileBytes(t, Path(dir))
	writes := []string{
		"INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('k', '{}', 't')",
		"UPDATE quota_cache SET quota_json = 'x'",
		"DELETE FROM quota_cache",
		"CREATE TABLE probe (a INTEGER)",
		"PRAGMA user_version = 999",
	}
	for _, stmt := range writes {
		if _, err := db.Exec(stmt); err == nil {
			t.Fatalf("write was accepted on the read-only pool: %s", stmt)
		}
	}
	if !bytes.Equal(before, fileBytes(t, Path(dir))) {
		t.Fatal("database file changed after rejected writes")
	}
}

func TestEveryPooledConnectionHasTheReadOnlyPragmas(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	conns := make([]*sql.Conn, 0, maxOpenConns)
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	want := map[string]string{
		"query_only":   "1",
		"foreign_keys": "1",
		"busy_timeout": "10000",
		"synchronous":  "2",
		"mmap_size":    "1073741824",
		"journal_mode": "wal",
	}
	for i := 0; i < maxOpenConns; i++ {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		for pragma, expect := range want {
			var got string
			if err := c.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != expect {
				t.Fatalf("conn %d: PRAGMA %s = %q, want %q", i, pragma, got, expect)
			}
		}
	}
}

func TestReadsSucceedWhileAWriterHoldsATransaction(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw, err := sql.Open("sqlite", "file:"+Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	ctx := context.Background()
	tx, err := rw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('k', '{}', 't')"); err != nil {
		t.Fatal(err)
	}
	db, err := Open(dir)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM quota_cache").Scan(&n); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if n != 0 {
		tx.Rollback()
		t.Fatalf("reader saw uncommitted row: %d", n)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
}

func TestDSNRejectsPathsThatWouldBreakTheURI(t *testing.T) {
	if _, err := DSN("/tmp/a?b.sqlite3"); err == nil {
		t.Fatal("expected a path containing ? to be rejected")
	}
	dsn, err := DSN("/tmp/a.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dsn, "mode=ro") || !strings.Contains(dsn, "query_only(1)") {
		t.Fatalf("DSN must be read-only: %s", dsn)
	}
}
