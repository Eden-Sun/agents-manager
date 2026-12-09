package responder

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func flowStore(t *testing.T) (*db.CoreStore, context.Context) {
	t.Helper()
	s, _, ctx := flowStoreConn(t)
	return s, ctx
}

func flowStoreConn(t *testing.T) (*db.CoreStore, *sql.DB, context.Context) {
	t.Helper()
	ctx := context.Background()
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
	if _, err := store.GetOrInit(ctx, s); err != nil {
		t.Fatal(err)
	}
	exec(t, ctx, s, "INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", db.Now())
	for _, b := range [][2]string{{"patrol", "AGM"}, {"resp", "AGM-responder"}, {"w1", "fixer"}, {"w2", "builder"}} {
		exec(t, ctx, s, "INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,'p',?,'claude','cc0',?,?)",
			b[0], b[1], "tok-"+b[0], db.Now())
	}
	if err := store.SetEnv(ctx, s, "patrol", "p", "/tmp"); err != nil {
		t.Fatal(err)
	}
	return s, rw, ctx
}

func exec(t *testing.T, ctx context.Context, s *db.CoreStore, stmt string, args ...any) {
	t.Helper()
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func configureResponder(t *testing.T, s *db.CoreStore, ctx context.Context) {
	t.Helper()
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "resp", "p", "/tmp"); err != nil {
		t.Fatal(err)
	}
}

func scalar(t *testing.T, ctx context.Context, s *db.CoreStore, stmt string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	}); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
	return n
}
