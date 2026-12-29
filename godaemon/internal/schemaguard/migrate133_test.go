package schemaguard

import (
	"context"
	"testing"
)

func TestMigrate133KeepsExistingSteersBound(t *testing.T) {
	db, path := baseDB(t)
	if _, err := db.Exec("INSERT INTO codex_steers (bot_id, client_request_id, turn_id, text_hash, delivery, message_id, created_at) VALUES ('b','old','t','h','ok','m','2026-01-01T00:00:00.000Z')"); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:133-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	var bound int
	if err := db.QueryRow("SELECT attachments_bound FROM codex_steers WHERE client_request_id = 'old'").Scan(&bound); err != nil || bound != 1 {
		t.Fatal(bound, err)
	}
}
