package schemaguard

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//go:embed testdata/base_v122.sql
var baseSQL string

const fixtureVersion int64 = 122

func openMigrateDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rwc&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func baseDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agents-manager.sqlite3")
	db := openMigrateDB(t, path)
	if _, err := db.Exec(baseSQL); err != nil {
		t.Fatalf("load base schema: %v", err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", fixtureVersion)); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func versionOf(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var v int64
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func hasTable(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func execStep(version int64, stmts ...string) Migration {
	return Migration{Version: version, Up: func(ctx context.Context, tx *sql.Tx) error {
		for _, s := range stmts {
			if _, err := tx.ExecContext(ctx, s); err != nil {
				return err
			}
		}
		return nil
	}}
}

func TestRealMigrationsTakeTheBaseSchemaToFresh(t *testing.T) {
	db, path := baseDB(t)
	res, err := Migrate(context.Background(), db, path)
	if err != nil {
		t.Fatal(err)
	}
	if res.To != PinnedVersion || versionOf(t, db) != PinnedVersion {
		t.Fatalf("migrated to %d (user_version %d), want %d", res.To, versionOf(t, db), PinnedVersion)
	}
	if err := Check(context.Background(), db); err != nil {
		t.Fatalf("base + Migrations must equal fresh.sql: %v", err)
	}
}

func TestMigrateAppliesStepsInOrderAndBacksUpFirst(t *testing.T) {
	db, path := baseDB(t)
	steps := []Migration{
		execStep(fixtureVersion+1, "CREATE TABLE mig_a(id TEXT PRIMARY KEY)"),
		execStep(fixtureVersion+2, "ALTER TABLE mig_a ADD COLUMN note TEXT"),
	}
	res, err := migrateWith(context.Background(), db, path, fixtureVersion, steps)
	if err != nil {
		t.Fatal(err)
	}
	if res.From != fixtureVersion || res.To != fixtureVersion+2 || versionOf(t, db) != fixtureVersion+2 {
		t.Fatalf("result %+v, user_version %d", res, versionOf(t, db))
	}
	if _, err := db.Exec("INSERT INTO mig_a(id, note) VALUES ('x','y')"); err != nil {
		t.Fatal(err)
	}
	if res.Backup != path+fmt.Sprintf(".v%d.bak", fixtureVersion) {
		t.Fatalf("backup path %q", res.Backup)
	}
	if info, err := os.Stat(res.Backup); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode: %v %v", info, err)
	}
	backup := openMigrateDB(t, res.Backup)
	if versionOf(t, backup) != fixtureVersion || hasTable(t, backup, "mig_a") {
		t.Fatal("backup must hold the database as it was before the first step")
	}
	again, err := migrateWith(context.Background(), db, path, fixtureVersion, steps)
	if err != nil || again.Backup != "" || again.From != again.To {
		t.Fatalf("second run must be a no-op: %+v %v", again, err)
	}
}

func TestMigrateKeepsADatedBackupWhenOneExists(t *testing.T) {
	db, path := baseDB(t)
	taken := path + fmt.Sprintf(".v%d.bak", fixtureVersion)
	if err := os.WriteFile(taken, []byte("earlier"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := migrateWith(context.Background(), db, path, fixtureVersion, []Migration{execStep(fixtureVersion+1, "CREATE TABLE mig_a(id TEXT)")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Backup == taken || !strings.HasPrefix(res.Backup, path+fmt.Sprintf(".v%d.", fixtureVersion)) {
		t.Fatalf("backup %q", res.Backup)
	}
	if b, _ := os.ReadFile(taken); string(b) != "earlier" {
		t.Fatal("existing backup was overwritten")
	}
}

func TestMigrateStopsAtTheFailingStepAndKeepsEarlierOnes(t *testing.T) {
	db, path := baseDB(t)
	boom := errors.New("boom")
	steps := []Migration{
		execStep(fixtureVersion+1, "CREATE TABLE mig_a(id TEXT)"),
		{Version: fixtureVersion + 2, Up: func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, "CREATE TABLE mig_b(id TEXT)"); err != nil {
				return err
			}
			return boom
		}},
	}
	res, err := migrateWith(context.Background(), db, path, fixtureVersion, steps)
	if !errors.Is(err, boom) || res.To != fixtureVersion+1 {
		t.Fatalf("res %+v err %v", res, err)
	}
	if versionOf(t, db) != fixtureVersion+1 || !hasTable(t, db, "mig_a") || hasTable(t, db, "mig_b") {
		t.Fatal("failed step must roll back alone")
	}
}

func TestMigrateCanRebuildAReferencedTableWithForeignKeysOff(t *testing.T) {
	db, path := baseDB(t)
	if _, err := db.Exec(`CREATE TABLE mig_p(id TEXT PRIMARY KEY);
		CREATE TABLE mig_c(id TEXT PRIMARY KEY, p TEXT NOT NULL REFERENCES mig_p(id) ON DELETE CASCADE);
		INSERT INTO mig_p VALUES ('p'); INSERT INTO mig_c VALUES ('c','p');`); err != nil {
		t.Fatal(err)
	}
	rebuild := execStep(fixtureVersion+1,
		"CREATE TABLE mig_p_new(id TEXT PRIMARY KEY, label TEXT NOT NULL DEFAULT '')",
		"INSERT INTO mig_p_new(id) SELECT id FROM mig_p",
		"DROP TABLE mig_p",
		"ALTER TABLE mig_p_new RENAME TO mig_p")
	rebuild.NoForeignKeys = true
	if _, err := migrateWith(context.Background(), db, path, fixtureVersion, []Migration{rebuild}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM mig_c").Scan(&n); err != nil || n != 1 {
		t.Fatalf("child rows lost in rebuild: n=%d err=%v", n, err)
	}
	var fk int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys not restored: %d %v", fk, err)
	}
}

func TestMigrateRefusesAStepThatBreaksForeignKeys(t *testing.T) {
	db, path := baseDB(t)
	if _, err := db.Exec(`CREATE TABLE mig_p(id TEXT PRIMARY KEY);
		CREATE TABLE mig_c(id TEXT PRIMARY KEY, p TEXT NOT NULL REFERENCES mig_p(id));
		INSERT INTO mig_p VALUES ('p'); INSERT INTO mig_c VALUES ('c','p');`); err != nil {
		t.Fatal(err)
	}
	bad := execStep(fixtureVersion+1, "DELETE FROM mig_p")
	bad.NoForeignKeys = true
	if _, err := migrateWith(context.Background(), db, path, fixtureVersion, []Migration{bad}); err == nil || !strings.Contains(err.Error(), "外鍵") {
		t.Fatalf("broken foreign key must fail the step: %v", err)
	}
	if versionOf(t, db) != fixtureVersion {
		t.Fatal("version moved after a failed step")
	}
}

func TestMigrateRefusesTooOldTooNewAndGappedLists(t *testing.T) {
	ctx := context.Background()
	db, path := baseDB(t)
	steps := []Migration{execStep(fixtureVersion + 1)}
	if _, err := migrateWith(ctx, db, path, fixtureVersion, []Migration{execStep(fixtureVersion + 2)}); err == nil || !strings.Contains(err.Error(), "逐版") {
		t.Fatalf("gapped list: %v", err)
	}
	for _, tc := range []struct {
		version int64
		want    error
	}{{fixtureVersion - 1, ErrTooOld}, {fixtureVersion + 2, ErrTooNew}} {
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", tc.version)); err != nil {
			t.Fatal(err)
		}
		res, err := migrateWith(ctx, db, path, fixtureVersion, steps)
		if !errors.Is(err, tc.want) || res.Backup != "" || versionOf(t, db) != tc.version {
			t.Fatalf("version %d: res %+v err %v", tc.version, res, err)
		}
	}
	if matches, _ := filepath.Glob(path + ".v*.bak"); len(matches) != 0 {
		t.Fatalf("refused migrations must not leave backups: %v", matches)
	}
}
