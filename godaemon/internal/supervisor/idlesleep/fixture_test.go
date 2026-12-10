package idlesleep

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func shadowStore(t *testing.T) *db.CoreStore {
	t.Helper()
	s, _ := shadowStoreCloser(t)
	return s
}

func shadowStoreCloser(t *testing.T) (*db.CoreStore, func()) {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return s, func() { _ = rw.Close() }
}

func execSQL(t *testing.T, s *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := s.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func seedBot(t *testing.T, s *db.CoreStore, id, name string) {
	t.Helper()
	execSQL(t, s, "INSERT OR IGNORE INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", db.Now())
	execSQL(t, s, "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at) VALUES (?,'p',?,'claude','[]',0,1,?,?)",
		id, name, "tok-"+id, db.Now())
}

func seedRun(t *testing.T, s *db.CoreStore, runID, botID string, startedAgo time.Duration) {
	t.Helper()
	execSQL(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,native_session_id,started_at) VALUES (?,?,'running','idle','sid-1',?)",
		runID, botID, time.Now().Add(-startedAgo).UTC().Format(time.RFC3339))
}

func activeRun(t *testing.T, s *db.CoreStore, botID string) *db.Run {
	t.Helper()
	var r *db.Run
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		r, err = db.ActiveRun(context.Background(), q, botID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func rustSource(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/idle_sleep.rs")
	if err != nil {
		t.Fatal(err)
	}
	return collapseSpace(string(b))
}

func ptr(s string) *string { return &s }
