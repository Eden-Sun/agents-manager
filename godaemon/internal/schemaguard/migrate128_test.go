package schemaguard

import (
	"context"
	"strings"
	"testing"
)

func TestMigrate128AddsSchedulesDayDoneKeepingRows(t *testing.T) {
	db, path := baseDB(t)
	seedV124Rows(t, db)
	if _, err := db.Exec("INSERT INTO schedules(id, project_id, bot_id, name, prompt, mode, tz, spec_json, created_at, updated_at) VALUES ('s1', 'p1', 'b1', 'S1', 'hello', 'daily', 'UTC', '{\"mode\":\"daily\",\"time\":\"09:00\"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:127-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := db.QueryRow("SELECT name FROM schedules WHERE id = 's1'").Scan(&before); err != nil {
		t.Fatal(err)
	}
	res, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:128-BaseVersion])
	if err != nil {
		t.Fatal(err)
	}
	if res.From != 127 || res.To != 128 || versionOf(t, db) != 128 || !strings.HasSuffix(res.Backup, ".v127.bak") {
		t.Fatalf("res %+v version %d", res, versionOf(t, db))
	}
	var name string
	var dayDone *string
	if err := db.QueryRow("SELECT name, day_done FROM schedules WHERE id = 's1'").Scan(&name, &dayDone); err != nil {
		t.Fatal(err)
	}
	if name != before || dayDone != nil {
		t.Fatalf("row changed across 128: name=%q day_done=%v", name, dayDone)
	}
	if _, err := db.Exec("UPDATE schedules SET day_done = '{\"date\":\"2026-12-25\",\"slots\":[\"10:30\"]}' WHERE id = 's1'"); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow("SELECT day_done FROM schedules WHERE id = 's1'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != `{"date":"2026-12-25","slots":["10:30"]}` {
		t.Fatalf("day_done round-trip: %q", stored)
	}
	again, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:128-BaseVersion])
	if err != nil || again.Backup != "" || again.From != 128 || again.To != 128 {
		t.Fatalf("second run must be a no-op: %+v %v", again, err)
	}
}
