package schemaguard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func v124DB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db, path := baseDB(t)
	if _, err := migrateWith(context.Background(), db, "", BaseVersion, Migrations[:124-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func seedV124Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		"INSERT INTO projects(id, path, label, created_at) VALUES ('p1', '/tmp/p1', 'P1', '2026-01-01T00:00:00Z')",
		"INSERT INTO bots(id, project_id, name, kind, model, hook_token, created_at) VALUES ('b1', 'p1', 'bot1', 'claude', 'opus', 'tok1', '2026-01-01T00:00:00Z')",
		"INSERT INTO bots(id, project_id, name, kind, model, parent_bot_id, managed_by, hook_token, created_at) VALUES ('b2', 'p1', 'bot1-child', 'claude', 'muse-ember-1.1-api', 'b1', 'child', 'tok2', '2026-01-01T00:00:01Z')",
		"INSERT INTO bots(id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('b3', 'p1', 'bot3', 'codex', 'tok3', '2026-01-01T00:00:02Z', '2026-01-02T00:00:00Z')",
		"INSERT INTO runs(id, bot_id, state, started_at, runtime_model) VALUES ('r1', 'b1', 'running', '2026-01-01T00:00:03Z', 'muse-ember-1.1')",
		"INSERT INTO runs(id, bot_id, state, started_at) VALUES ('r2', 'b2', 'stopped', '2026-01-01T00:00:04Z')",
		"INSERT INTO conversations(id, bot_id, created_at) VALUES ('c1', 'b1', '2026-01-01T00:00:05Z')",
		"INSERT INTO turns(id, conversation_id, run_id, origin, status, created_at) VALUES ('t1', 'c1', 'r1', 'web', 'queued', '2026-01-01T00:00:06Z')",
		"INSERT INTO messages(id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m1', 'c1', 't1', 'user', 'hello', 'web', '2026-01-01T00:00:06Z')",
		"INSERT INTO child_credentials(spawn_id, token_hash, parent_bot_id, child_name, host, herdr_session, pane_id, child_bot_id, run_id, created_at, expires_at) VALUES ('s1', 'h1', 'b1', 'bot1-child', 'local', 'ses', 'pane1', 'b2', 'r2', '2026-01-01T00:00:07Z', '2026-01-01T01:00:00Z')",
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("seed %q: %v", s, err)
		}
	}
}

func snapshotRows(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	probe, err := db.Query(fmt.Sprintf("SELECT * FROM %s LIMIT 0", table))
	if err != nil {
		t.Fatal(err)
	}
	cols, err := probe.Columns()
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()
	rows, err := db.Query(fmt.Sprintf("SELECT * FROM %s ORDER BY %q", table, cols[0]))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = fmt.Sprintf("%T:%v", v, v)
		}
		out = append(out, strings.Join(parts, "|"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMigrate125BotsKindRebuildKeepsEveryRow(t *testing.T) {
	db, path := v124DB(t)
	seedV124Rows(t, db)
	tables := []string{"bots", "runs", "turns", "messages", "child_credentials", "conversations", "projects"}
	before := map[string][]string{}
	for _, tb := range tables {
		before[tb] = snapshotRows(t, db, tb)
	}
	res, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:125-BaseVersion])
	if err != nil {
		t.Fatal(err)
	}
	if res.From != 124 || res.To != 125 || versionOf(t, db) != 125 {
		t.Fatalf("res %+v version %d", res, versionOf(t, db))
	}
	for _, tb := range tables {
		after := snapshotRows(t, db, tb)
		if strings.Join(after, "\n") != strings.Join(before[tb], "\n") {
			t.Fatalf("table %s changed across migration\nbefore %q\nafter %q", tb, before[tb], after)
		}
	}
	fkRows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	fkCount := 0
	for fkRows.Next() {
		fkCount++
	}
	fkRows.Close()
	if fkCount != 0 {
		t.Fatalf("foreign_key_check must be clean, got %d rows", fkCount)
	}
	if _, err := db.Exec("INSERT INTO bots(id, project_id, name, kind, model, hook_token, created_at) VALUES ('b4', 'p1', 'bot4', 'muse-claude', 'muse-ember-1.1-api', 'tok4', '2026-01-01T00:00:08Z')"); err != nil {
		t.Fatalf("muse-claude kind must be insertable after 125: %v", err)
	}
	if _, err := db.Exec("INSERT INTO bots(id, project_id, name, kind, hook_token, created_at) VALUES ('b5', 'p1', 'bot5', 'bogus-kind', 'tok5', '2026-01-01T00:00:08Z')"); err == nil {
		t.Fatal("bogus kind must still be refused by the CHECK")
	}
	again, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:125-BaseVersion])
	if err != nil || again.Backup != "" || again.From != 125 || again.To != 125 {
		t.Fatalf("second run must be a no-op: %+v %v", again, err)
	}
	if _, err := Migrate(context.Background(), db, path); err != nil {
		t.Fatal(err)
	}
	if err := Check(context.Background(), db); err != nil {
		t.Fatalf("check after the remaining steps: %v", err)
	}
}

func TestMigrate125InterruptedRollsBack(t *testing.T) {
	db, path := v124DB(t)
	seedV124Rows(t, db)
	before := snapshotRows(t, db, "bots")
	boom := errors.New("boom")
	steps := []Migration{
		{Version: 125, NoForeignKeys: true, Up: func(ctx context.Context, tx *sql.Tx) error {
			if err := migrate125BotsKind(ctx, tx); err != nil {
				return err
			}
			return boom
		}},
	}
	if _, err := migrateWith(context.Background(), db, path, 124, steps); !errors.Is(err, boom) {
		t.Fatalf("want boom, got %v", err)
	}
	if versionOf(t, db) != 124 {
		t.Fatalf("user_version must stay %d, got %d", 124, versionOf(t, db))
	}
	if hasTable(t, db, "bots_new") {
		t.Fatal("bots_new must be rolled back")
	}
	if after := snapshotRows(t, db, "bots"); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("bots changed despite rollback\nbefore %q\nafter %q", before, after)
	}
	if _, err := db.Exec("INSERT INTO bots(id, project_id, name, kind, hook_token, created_at) VALUES ('b9', 'p1', 'bot9', 'muse-claude', 'tok9', '2026-01-01T00:00:09Z')"); err == nil {
		t.Fatal("rolled-back schema must still refuse muse-claude")
	}
}

func seedDanglingLedgerItem(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec("PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO ledger_items(id, project_id, code_no, source_message_id, title, created_at, updated_at) VALUES ('l1', 'p1', 1, 'missing-message', 'orphan', '2026-01-01T00:00:09Z', '2026-01-01T00:00:09Z')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatal(err)
	}
}

func TestMigrate125KeepsPreExistingForeignKeyViolations(t *testing.T) {
	db, path := v124DB(t)
	seedV124Rows(t, db)
	seedDanglingLedgerItem(t, db)
	before := snapshotRows(t, db, "ledger_items")
	res, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:125-BaseVersion])
	if err != nil {
		t.Fatal(err)
	}
	if res.To != 125 || versionOf(t, db) != 125 {
		t.Fatalf("res %+v version %d", res, versionOf(t, db))
	}
	after := snapshotRows(t, db, "ledger_items")
	if strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("pre-existing dangling row changed\nbefore %q\nafter %q", before, after)
	}
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var table, parent string
		var rowid sql.NullInt64
		var fkid int64
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			t.Fatal(err)
		}
		count++
		if table != "ledger_items" || parent != "messages" {
			t.Fatalf("unexpected violation %s -> %s", table, parent)
		}
	}
	if count != 1 {
		t.Fatalf("pre-existing violation must remain exactly one, got %d", count)
	}
}

func TestMigrateNewForeignKeyViolationFailsAndRollsBack(t *testing.T) {
	db, path := v124DB(t)
	seedV124Rows(t, db)
	steps := []Migration{
		{Version: 125, NoForeignKeys: true, Up: func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO ledger_items(id, project_id, code_no, source_message_id, title, created_at, updated_at) VALUES ('l1', 'p1', 1, 'missing-message', 'orphan', '2026-01-01T00:00:09Z', '2026-01-01T00:00:09Z')")
			return err
		}},
	}
	if _, err := migrateWith(context.Background(), db, path, 124, steps); err == nil || !strings.Contains(err.Error(), "外鍵") {
		t.Fatalf("new violation must fail the step: %v", err)
	}
	if versionOf(t, db) != 124 {
		t.Fatalf("version must stay %d, got %d", 124, versionOf(t, db))
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM ledger_items WHERE id='l1'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rolled-back row must be absent: n=%d err=%v", n, err)
	}
}

func TestMigrate125RefusesUnknownBotsColumn(t *testing.T) {
	db, path := v124DB(t)
	seedV124Rows(t, db)
	if _, err := db.Exec("ALTER TABLE bots ADD COLUMN surprise TEXT"); err != nil {
		t.Fatal(err)
	}
	if _, err := Migrate(context.Background(), db, path); err == nil || !strings.Contains(err.Error(), "surprise") {
		t.Fatalf("unknown bots column must fail the migration: %v", err)
	}
	if versionOf(t, db) != 124 {
		t.Fatalf("version must stay %d, got %d", 124, versionOf(t, db))
	}
	if hasTable(t, db, "bots_new") {
		t.Fatal("bots_new must be rolled back")
	}
}
