package schemaguard

import (
	"context"
	"slices"
	"testing"
)

func TestMigrate131AddsWorkModeOffToEveryProject(t *testing.T) {
	db, path := baseDB(t)
	seedV124Rows(t, db)
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:130-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	runs := snapshotRows(t, db, "runs")
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:131-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	var on int
	if err := db.QueryRow("SELECT COUNT(*) FROM projects WHERE work_mode != 0").Scan(&on); err != nil || on != 0 {
		t.Fatal(on, err)
	}
	if !slices.Equal(snapshotRows(t, db, "runs"), runs) {
		t.Fatal("no existing row may change")
	}
}
