package db

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func livePool(t *testing.T, dir string) (*sql.DB, *CoreStore, func()) {
	t.Helper()
	conn, store, release, err := OpenLiveCore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return conn, store, release
}

func TestLiveOpenPublishesOneGuardedWriterAndReopensWithoutDDL(t *testing.T) {
	dir := t.TempDir()
	conn, store, release := livePool(t, dir)
	if IsShadow(conn) || conn.Stats().MaxOpenConnections != LiveMaxConns {
		t.Fatalf("shadow=%v stats=%+v", IsShadow(conn), conn.Stats())
	}
	if w, err := SharedRW(dir); err != nil || w != conn {
		t.Fatalf("different shared writer: %p %v", w, err)
	}
	if _, _, _, err := OpenLiveCore(dir); err == nil {
		t.Fatal("second live writer")
	}
	for pragma, want := range map[string]string{"journal_mode": "wal", "busy_timeout": "10000", "synchronous": "2", "foreign_keys": "1", "user_version": fmt.Sprint(schemaguard.PinnedVersion)} {
		var got string
		if err := conn.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Fatalf("%s=%q want %q: %v", pragma, got, want, err)
		}
	}
	for _, stmt := range []string{"CREATE TABLE unexpected(id)", "PRAGMA user_version=1", "ATTACH ':memory:' AS other"} {
		if _, err := conn.Exec(stmt); err == nil {
			t.Fatalf("permitted %s", stmt)
		}
	}
	if _, err := NewCoreStore(conn); err == nil {
		t.Fatal("shadow constructor accepted live pool")
	}
	if err := store.Write(t.Context(), func(q CoreConn) error {
		_, err := q.ExecContext(t.Context(), "INSERT INTO projects(id,path,label,created_at) VALUES ('p','/p','kept','t')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var schema int
	if err := conn.QueryRow("PRAGMA schema_version").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	release()
	if err := conn.Ping(); err == nil {
		t.Fatal("live writer still open")
	}
	reopened, _, _ := livePool(t, dir)
	var label string
	var version int
	if err := reopened.QueryRow("SELECT label,schema_version FROM projects,pragma_schema_version WHERE id='p'").Scan(&label, &version); err != nil || label != "kept" || version != schema {
		t.Fatalf("label=%q schema=%d want %d err=%v", label, version, schema, err)
	}
}

func TestLiveOpenRefusesALinkWithoutTouchingItsTarget(t *testing.T) {
	dir := t.TempDir()
	target := makeDataDir(t, schemaguard.PinnedVersion)
	before := fileBytes(t, Path(target))
	if err := os.Symlink(Path(target), Path(dir)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := OpenLiveCore(dir); err == nil || !bytes.Equal(before, fileBytes(t, Path(target))) {
		t.Fatalf("followed database link: %v", err)
	}
}

func TestLiveOpenRejectsIncompatibleDatabasesWithoutChangingThem(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		version      int64
	}{
		{"older", "rust-legacy", schemaguard.BaseVersion - 1},
		{"newer", "比支援的", schemaguard.PinnedVersion + 1},
		{"drift", "schema drift", schemaguard.PinnedVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := makeDataDir(t, tc.version)
			if tc.name == "drift" {
				setupRaw(t, dir, "DROP TRIGGER turns_status_transition")
			}
			before := fileBytes(t, Path(dir))
			_, _, _, err := OpenLiveCore(dir)
			if err == nil || !strings.Contains(err.Error(), tc.reason) || !bytes.Equal(before, fileBytes(t, Path(dir))) {
				t.Fatalf("unexpected refusal or file changed: %v", err)
			}
		})
	}
}

const liveSeed = `
INSERT INTO projects(id,path,label,created_at) VALUES ('p','/p','test','t');
INSERT INTO bots(id,project_id,name,kind,model,hook_token,created_at) VALUES
 ('a','p','a','claude','opus','a','t'),('b','p','b','codex','gpt-5.6-terra','b','t');
INSERT INTO runs(id,bot_id,state,native_session_id,started_at) VALUES
 ('r','a','stopped','s','2024-01-02'),('other','b','stopped','s','2024-01-02');
INSERT INTO bot_sleeps(bot_id,slept_at) VALUES ('a','2024-01-01'),('b','2024-01-01');
INSERT INTO hook_events(id,bot_id,provider,source,body_json,received_at) VALUES
 ('e','a','claude','http','{"run_id":"r","payload":{"hook_event_name":"SessionStart","session_id":"s"}}','t'),
 ('f','b','claude','http','{"run_id":"other","payload":{"hook_event_name":"SessionStart","session_id":"s","agent_id":"child"}}','t');
INSERT INTO schedules(id,project_id,bot_id,name,prompt,mode,tz,spec_json,created_at,updated_at,code_no) VALUES
 ('s','p','a','x','x','once','UTC','{}','a','t',3),('z','p','a','y','y','once','UTC','{}','b','t',0),
 ('y','p','a','z','z','once','UTC','{}','b','t',0);
INSERT INTO conversations(id,bot_id,created_at) VALUES ('c','a','t');
INSERT INTO turns(id,conversation_id,origin,status,created_at,delivered_at,delivery_verified,native_turn_id,source_event_id,client_request_id)
 VALUES ('t','c','web','completed','2024-01-01','2024-01-02',0,'n','e','keepalive:1');
INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES ('m','c','t','user','x','web','2024-01-01');
UPDATE messages SET keep_warm=0;
INSERT INTO supervisor_incidents(id,supervisor_id,kind,resource,first_seen_at,last_seen_at) VALUES
 ('i','s','responder_needs_login','patrol','t','t'),('j','s','responder_needs_login','other','t','t');
INSERT INTO supervisor_inbox(id,supervisor_id,event_key,kind,claimed_by,created_at,updated_at) VALUES ('i','s','k','x','patrol','t','t');
INSERT INTO bot_reads(bot_id, read_at) VALUES ('a','2024-01-01T08:00:00+08:00');
INSERT INTO release_triage(kind,version,status,issue_numbers_json,created_at,updated_at)
 VALUES ('codex','v','published','[{"created_at":"2024-01-01T00:00:00.1234Z"},{"created_at":"2024-01-02T00:00:00Z","comment":true}]','t','t');`

func TestLiveOpenRepairsRustRowsExactlyOnce(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	setupRaw(t, dir, liveSeed)
	for range 2 {
		conn, _, release := livePool(t, dir)
		for query, want := range map[string]string{
			"SELECT group_concat(bot_id) FROM bot_sleeps":                                      "b",
			"SELECT group_concat(model) FROM (SELECT model FROM bots ORDER BY id)":             "claude-opus-5-5,gpt-6-sol",
			"SELECT group_concat(code_no) FROM (SELECT code_no FROM schedules ORDER BY id)":    "3,4,5",
			"SELECT restamp_pending || delivery_verified FROM turns":                           "11",
			"SELECT keep_warm FROM messages":                                                   "1",
			"SELECT kind FROM supervisor_incidents WHERE id='i'":                               "role_unavailable",
			"SELECT status FROM supervisor_incidents WHERE id='j' AND resolved_at IS NOT NULL": "resolved",
			"SELECT claimed_by IS NULL FROM supervisor_inbox":                                  "1",
			"SELECT read_at FROM bot_reads":                                                    "2024-01-01T00:00:00.000Z",
			"SELECT group_concat(created_at) FROM release_triage_issue_creates":                "2024-01-01T00:00:00.123400000Z",
		} {
			var got string
			if err := conn.QueryRow(query).Scan(&got); err != nil || got != want {
				t.Errorf("%s: got %q want %q err=%v", query, got, want, err)
			}
		}
		release()
	}
}

func TestLiveOpenRollsBackEveryRepairOnFailure(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	setupRaw(t, dir, liveSeed, "CREATE TRIGGER stop_repair BEFORE DELETE ON bot_sleeps BEGIN SELECT RAISE(ABORT,'stop repair'); END")
	if _, _, _, err := OpenLiveCore(dir); err == nil || !strings.Contains(err.Error(), "stop repair") {
		t.Fatalf("open: %v", err)
	}
	conn, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var model string
	if err := conn.QueryRow("SELECT model FROM bots WHERE id='a'").Scan(&model); err != nil || model != "opus" {
		t.Fatalf("partial repair: model=%q err=%v", model, err)
	}
}
