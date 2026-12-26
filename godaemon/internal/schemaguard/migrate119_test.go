package schemaguard

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

//go:embed testdata/base_v118.sql
var base118SQL string

//go:embed testdata/seed_v118.sql
var seed118SQL string

func db118(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agents-manager.sqlite3")
	db := openMigrateDB(t, path)
	if _, err := db.Exec(base118SQL + "PRAGMA user_version = 118;"); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func seeded118(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db, path := db118(t)
	if _, err := db.Exec(seed118SQL); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func purgeRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT bot_id || '@' || host || ' purged=' || CASE WHEN purged_at IS NULL THEN '-' WHEN purged_at < '2026-12-26' THEN purged_at ELSE 'now' END
		|| ' attempts=' || attempts || ' error=' || COALESCE(last_error,'-') || ' next=' || COALESCE(next_attempt_at,'-')
		|| ' updated=' || CASE WHEN updated_at < '2026-12-26' THEN updated_at ELSE 'now' END FROM remote_bot_dir_purges ORDER BY bot_id, host`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func rowsFrom033() []string {
	return []string{
		"del-far-owed@far purged=- attempts=3 error=Permission denied next=2026-12-02T01:00:00.000Z updated=2026-12-02T00:55:00.000Z",
		"del-far-purged@far purged=2026-12-02T00:01:00.000Z attempts=2 error=- next=- updated=2026-12-02T00:01:00.000Z",
		"del-far-unmarked@far purged=- attempts=0 error=- next=- updated=now",
		"del-gone@far purged=- attempts=0 error=- next=- updated=2026-12-03T00:00:00.000Z",
		"del-handed@far purged=- attempts=0 error=- next=- updated=now",
		"del-local@local purged=now attempts=0 error=- next=- updated=now",
		"del-moved@old-host purged=- attempts=0 error=- next=- updated=2026-12-03T00:00:00.000Z",
		"no-such-bot@far purged=- attempts=1 error=orphan next=- updated=2026-12-02T00:55:00.000Z",
	}
}

func tableNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	objects, err := ReadObjects(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, o := range objects {
		if o.Kind == "table" {
			names = append(names, o.Name)
		}
	}
	return names
}

func TestMigrateFromV032MatchesTheV033Route(t *testing.T) {
	db, path := seeded118(t)
	ctx := context.Background()
	before := map[string][]string{}
	for _, name := range tableNames(t, db) {
		before[name] = snapshotRows(t, db, name)
	}
	res, err := migrateWith(ctx, db, path, BaseVersion, Migrations[:122-BaseVersion])
	if err != nil || res.From != 118 || res.To != 122 || res.Backup != path+".v118.bak" {
		t.Fatalf("upgrade from v0.3.2: %+v %v", res, err)
	}
	backup := openFile(t, "file:"+res.Backup+"?mode=ro")
	assertFreshSchemaPin(t, backup, Pin{118, "adbb72ff777a278e"})
	assertFreshSchemaPin(t, db, Pin{122, "36796fca992a8709"})
	if got := purgeRows(t, db); !slices.Equal(got, rowsFrom033()) {
		t.Errorf("remote_bot_dir_purges:\n%s\nwant what v0.3.3 writes:\n%s", strings.Join(got, "\n"), strings.Join(rowsFrom033(), "\n"))
	}
	added := map[string]string{"messages": "|<nil>:<nil>", "relay_requests": "|<nil>:<nil>", "identity_prefs": "|int64:0"}
	for name, rows := range before {
		if !slices.Equal(snapshotRows(t, backup, name), rows) {
			t.Errorf("backup lost rows of %s", name)
		}
		if name == "remote_bot_dir_purges" {
			continue
		}
		for i := range rows {
			rows[i] += added[name]
		}
		if got := snapshotRows(t, db, name); !slices.Equal(got, rows) {
			t.Errorf("%s changed:\n%v\nwant\n%v", name, got, rows)
		}
	}
	if got := snapshotRows(t, db, "agy_kickstarts"); len(got) != 0 {
		t.Errorf("agy_kickstarts must start empty: %v", got)
	}
	res, err = Migrate(ctx, db, path)
	if err != nil || res.To != PinnedVersion {
		t.Fatalf("upgrade to the current schema: %+v %v", res, err)
	}
	if err := Check(ctx, db); err != nil {
		t.Fatal(err)
	}
	if got := purgeRows(t, db); !slices.Equal(got, rowsFrom033()) {
		t.Errorf("later steps changed the purge rows: %v", got)
	}
}

func TestMigrationsFromV032MatchEveryPin(t *testing.T) {
	db, _ := db118(t)
	for _, pin := range History() {
		if _, err := migrateWith(context.Background(), db, "", BaseVersion, Migrations[:pin.Version-BaseVersion]); err != nil {
			t.Fatal(err)
		}
		assertFreshSchemaPin(t, db, pin)
	}
}

func TestMigrateFinishesAnUpgradeThatV033LeftHalfDone(t *testing.T) {
	db, path := seeded118(t)
	for _, step := range []Migration{Migrations[1], Migrations[2], Migrations[0]} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := step.Up(context.Background(), tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	first := snapshotRows(t, db, "remote_bot_dir_purges")
	if _, err := Migrate(context.Background(), db, path); err != nil {
		t.Fatal(err)
	}
	if got := snapshotRows(t, db, "remote_bot_dir_purges"); !slices.Equal(got, first) {
		t.Fatalf("the backfill ran twice: %v", got)
	}
	if err := Check(context.Background(), db); err != nil {
		t.Fatal(err)
	}
}

func TestMigrate119RollsBackAsAWhole(t *testing.T) {
	db, path := seeded118(t)
	before := snapshotRows(t, db, "remote_bot_dir_purges")
	boom := errors.New("after the rebuild")
	steps := []Migration{{Version: 119, Up: func(ctx context.Context, tx *sql.Tx) error {
		if err := migrate119RemotePurgesByHost(ctx, tx); err != nil {
			return err
		}
		return boom
	}}}
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, steps); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	assertFreshSchemaPin(t, db, Pin{118, "adbb72ff777a278e"})
	if got := snapshotRows(t, db, "remote_bot_dir_purges"); !slices.Equal(got, before) {
		t.Fatalf("rows changed after a rollback: %v", got)
	}
}
