package schemaguard

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func TestMigrate126AddsAnEmptyRunsLaunchModel(t *testing.T) {
	db, path := baseDB(t)
	seedV124Rows(t, db)
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:125-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	before := snapshotRows(t, db, "runs")
	res, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:126-BaseVersion])
	if err != nil {
		t.Fatal(err)
	}
	if res.From != 125 || res.To != 126 || versionOf(t, db) != 126 {
		t.Fatalf("res %+v version %d", res, versionOf(t, db))
	}
	after := snapshotRows(t, db, "runs")
	if len(after) != len(before) {
		t.Fatalf("runs rows changed: before %q after %q", before, after)
	}
	for i := range after {
		if after[i] != before[i]+"|<nil>:<nil>" {
			t.Fatalf("run row %d must keep its values and get a NULL launch_model\nbefore %q\nafter %q", i, before[i], after[i])
		}
	}
	if _, err := db.Exec("UPDATE runs SET launch_model = 'muse-ember-1.1-api' WHERE id = 'r1'"); err != nil {
		t.Fatal(err)
	}
	var got sql.NullString
	if err := db.QueryRow("SELECT launch_model FROM runs WHERE id = 'r1'").Scan(&got); err != nil || got.String != "muse-ember-1.1-api" {
		t.Fatalf("launch_model = %v %v", got, err)
	}
	again, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:126-BaseVersion])
	if err != nil || again.Backup != "" || again.From != 126 || again.To != 126 {
		t.Fatalf("second run must be a no-op: %+v %v", again, err)
	}
	if _, err := Migrate(context.Background(), db, path); err != nil {
		t.Fatal(err)
	}
	if err := Check(context.Background(), db); err != nil {
		t.Fatalf("check after the remaining steps: %v", err)
	}
	if !strings.HasSuffix(res.Backup, ".v125.bak") {
		t.Fatalf("backup %q must be taken from v125", res.Backup)
	}
}
