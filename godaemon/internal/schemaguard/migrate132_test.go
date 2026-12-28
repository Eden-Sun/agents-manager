package schemaguard

import (
	"context"
	"testing"
)

func TestMigrate132StampsOnlyProjectsAlreadyInWorkMode(t *testing.T) {
	db, path := baseDB(t)
	seedV124Rows(t, db)
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:131-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE projects SET work_mode = 1 WHERE id = (SELECT id FROM projects ORDER BY id LIMIT 1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:132-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	var stamped, wrong int
	if err := db.QueryRow("SELECT COUNT(*) FROM projects WHERE work_mode = 1 AND work_mode_since IS NOT NULL").Scan(&stamped); err != nil || stamped != 1 {
		t.Fatal(stamped, err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM projects WHERE work_mode = 0 AND work_mode_since IS NOT NULL").Scan(&wrong); err != nil || wrong != 0 {
		t.Fatal(wrong, err)
	}
}
