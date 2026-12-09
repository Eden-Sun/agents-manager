package maint

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func shadowStore(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, seed)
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
	return s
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

func scalarString(t *testing.T, s *db.CoreStore, stmt string, args ...any) string {
	t.Helper()
	var out *string
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var v *string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = v
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if out == nil {
		return "<null>"
	}
	return *out
}

func seedProject(t *testing.T, s *db.CoreStore) {
	t.Helper()
	execSQL(t, s, "INSERT OR IGNORE INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", db.Now())
}

func seedBot(t *testing.T, s *db.CoreStore, id string) {
	t.Helper()
	seedProject(t, s)
	execSQL(t, s, "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at) VALUES (?,'p',?,'claude','[]',0,1,?,?)",
		id, id, "tok-"+id, db.Now())
}

func ownerOf(t *testing.T, s *db.CoreStore, id string) string {
	t.Helper()
	return scalarString(t, s, "SELECT COALESCE(claimed_by, role) FROM supervisor_inbox WHERE id=?", id)
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func readRustSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return collapseSpace(string(b))
}
