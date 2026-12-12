//go:build unix

package promote

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const checkpointSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, managed_by, created_at) VALUES ('b','p','kid','claude','h','child','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('r','b','running','idle','pane-kid','test','2026-10-01T00:00:00.000Z');`

func storeWith(t *testing.T, extra string) *db.CoreStore {
	t.Helper()
	s, _ := testdb.ShadowStore(t, checkpointSeed+extra)
	return s
}

func runSession(t *testing.T, s *db.CoreStore, runID string) (sid, path sql.NullString) {
	t.Helper()
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT native_session_id, transcript_path FROM runs WHERE id = ?", runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatal("run missing")
		}
		return rows.Scan(&sid, &path)
	})
	if err != nil {
		t.Fatal(err)
	}
	return sid, path
}

func transcriptFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTheRecordedSessionIsTheRunWrittenLastWhenTwoShareAMillisecond(t *testing.T) {
	file := transcriptFile(t)
	s := storeWith(t, `
INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at) VALUES ('r-zzz-earlier','b','exited','idle','native-earlier','`+file+`','2026-10-01T00:00:00.000Z');
INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at) VALUES ('r-aaa-latest','b','exited','idle','native-latest','`+file+`','2026-10-01T00:00:00.000Z');`)
	got, err := LocateRecorded(context.Background(), s, "b")
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != "native-latest" || got.Src != file {
		t.Fatalf("%+v", got)
	}
}

func TestARecordedSessionWhoseTranscriptIsGoneIsNotFound(t *testing.T) {
	s := storeWith(t, `
INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at) VALUES ('r2','b','exited','idle','native','/nonexistent/t.jsonl','2026-10-02T00:00:00.000Z');`)
	if _, err := LocateRecorded(context.Background(), s, "b"); reason(t, err) != "session_not_found" {
		t.Fatal(err)
	}
	empty := storeWith(t, "")
	if _, err := LocateRecorded(context.Background(), empty, "b"); reason(t, err) != "session_not_found" {
		t.Fatal(err)
	}
}

func TestCheckpointRecordsTheSessionOnAnEmptyRun(t *testing.T) {
	s := storeWith(t, "")
	file := transcriptFile(t)
	if err := CheckpointSession(context.Background(), s, "r", Located{SessionID: "sid", Src: file}); err != nil {
		t.Fatal(err)
	}
	sid, path := runSession(t, s, "r")
	if sid.String != "sid" || path.String != file {
		t.Fatalf("%v %v", sid, path)
	}
	if err := CheckpointSession(context.Background(), s, "r", Located{SessionID: "sid", Src: file}); err != nil {
		t.Fatalf("same session again must pass: %v", err)
	}
}

func TestCheckpointNeverReplacesADifferentRecordedSession(t *testing.T) {
	file := transcriptFile(t)
	s := storeWith(t, `UPDATE runs SET native_session_id = 'other', transcript_path = '`+file+`' WHERE id = 'r';`)
	if err := CheckpointSession(context.Background(), s, "r", Located{SessionID: "sid", Src: file}); err == nil {
		t.Fatal("a different recorded session was accepted")
	}
	if sid, _ := runSession(t, s, "r"); sid.String != "other" {
		t.Fatalf("overwritten: %v", sid)
	}
}

func TestCheckpointRefusesARecordWhoseTranscriptIsGone(t *testing.T) {
	s := storeWith(t, `UPDATE runs SET native_session_id = 'sid', transcript_path = '/nonexistent/t.jsonl' WHERE id = 'r';`)
	if err := CheckpointSession(context.Background(), s, "r", Located{SessionID: "sid", Src: "/x"}); err == nil {
		t.Fatal("accepted a record without a transcript")
	}
	if err := CheckpointSession(context.Background(), s, "missing", Located{SessionID: "sid", Src: "/x"}); err == nil {
		t.Fatal("accepted a missing run")
	}
}
