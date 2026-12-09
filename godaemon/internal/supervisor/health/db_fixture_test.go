package health

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var errInjected = errors.New("injected inbox failure")

func execSQL(t *testing.T, s *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := s.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func seedProject(t *testing.T, s *db.CoreStore) {
	t.Helper()
	execSQL(t, s, "INSERT OR IGNORE INTO projects (id,path,label,created_at) VALUES ('proj','/tmp','proj',?)", db.Now())
}

func seedBot(t *testing.T, s *db.CoreStore, id, name string, autostart int64) {
	t.Helper()
	seedProject(t, s)
	execSQL(t, s, "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at) VALUES (?,'proj',?,'claude','[]',?,1,?,?)",
		id, name, autostart, "tok-"+id, db.Now())
}

func seedRun(t *testing.T, s *db.CoreStore, runID, botID, state, agentStatus, startedAt string) {
	t.Helper()
	execSQL(t, s, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,?,?,?)", runID, botID, state, agentStatus, startedAt)
}

func countRows(t *testing.T, s *db.CoreStore, stmt string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := s.Read(func(q db.CoreConn) error {
		var err error
		n, err = scalarInt(context.Background(), q, stmt, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}
