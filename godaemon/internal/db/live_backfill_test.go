package db

import (
	"database/sql"
	"fmt"
	"testing"
)

const legacyRows = `
INSERT OR IGNORE INTO projects(id,path,label,created_at) VALUES ('p','/p','p','2026-01-01T00:00:00.000Z');
INSERT INTO bots(id,project_id,name,kind,model,hook_token,created_at) VALUES ('codex-%[1]s','p','codex-%[1]s','codex','gpt-5.6-luna','tok-%[1]s','2026-01-01T00:00:00.000Z');
INSERT INTO supervisor_incidents(id,supervisor_id,kind,resource,first_seen_at,last_seen_at) VALUES ('inc-%[1]s','default','responder_needs_login','other-%[1]s','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z');
INSERT INTO supervisor_inbox(id,supervisor_id,event_key,kind,state,claimed_by,created_at,updated_at) VALUES ('inbox-%[1]s','default','k-%[1]s','note','pending','patrol','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z');
INSERT INTO bot_reads(bot_id,read_at,message_id) VALUES ('reader-%[1]s','2026-01-01T00:00:00Z','');`

type legacyState struct {
	model, incident, readAt string
	claimed                 sql.NullString
}

func seedLegacy(t *testing.T, store *CoreStore, tag string) {
	t.Helper()
	if err := store.Write(t.Context(), func(q CoreConn) error {
		_, err := q.ExecContext(t.Context(), fmt.Sprintf(legacyRows, tag))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func readLegacy(t *testing.T, conn *sql.DB, tag string) legacyState {
	t.Helper()
	var s legacyState
	for query, dest := range map[string]any{
		"SELECT model FROM bots WHERE id='codex-" + tag + "'":                  &s.model,
		"SELECT status FROM supervisor_incidents WHERE id='inc-" + tag + "'":   &s.incident,
		"SELECT claimed_by FROM supervisor_inbox WHERE id='inbox-" + tag + "'": &s.claimed,
		"SELECT read_at FROM bot_reads WHERE bot_id='reader-" + tag + "'":      &s.readAt,
	} {
		if err := conn.QueryRow(query).Scan(dest); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	return s
}

func TestLegacyBootFixesRunOncePerDatabaseAndTheRestRunOnEveryBoot(t *testing.T) {
	dir := t.TempDir()
	conn, store, release := livePool(t, dir)
	var marked int
	if err := conn.QueryRow("SELECT COUNT(*) FROM release_triage_migrations WHERE name=?", legacyFixesMarker).Scan(&marked); err != nil || marked != 1 {
		t.Fatalf("the first boot must record that the legacy fixes ran: %d %v", marked, err)
	}
	if err := store.Write(t.Context(), func(q CoreConn) error {
		_, err := q.ExecContext(t.Context(), "DELETE FROM release_triage_migrations WHERE name=?", legacyFixesMarker)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seedLegacy(t, store, "old")
	release()

	conn, store, release = livePool(t, dir)
	fixed := legacyState{model: "gpt-6-luna", incident: "resolved", readAt: "2026-01-01T00:00:00.000Z"}
	if got := readLegacy(t, conn, "old"); got != fixed {
		t.Fatalf("a database that never ran the legacy fixes must get them: %+v", got)
	}
	seedLegacy(t, store, "new")
	release()

	conn, _, _ = livePool(t, dir)
	untouched := legacyState{model: "gpt-6-luna", incident: "open", readAt: "2026-01-01T00:00:00.000Z", claimed: sql.NullString{String: "patrol", Valid: true}}
	if got := readLegacy(t, conn, "new"); got != untouched {
		t.Fatalf("after the first run only the every-boot fixes may touch new rows: %+v", got)
	}
	if got := readLegacy(t, conn, "old"); got != fixed {
		t.Fatalf("rows fixed earlier must stay fixed: %+v", got)
	}
}
