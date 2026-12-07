package testdb

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func Fresh(t *testing.T, seed string) (string, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	_, self, _, _ := runtime.Caller(0)
	fresh, err := os.ReadFile(filepath.Join(filepath.Dir(self), "..", "schemaguard", "fresh.sql"))
	if err != nil {
		t.Fatal(err)
	}
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	rw.SetMaxOpenConns(1)
	if _, err := rw.Exec(string(fresh)); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.Exec(fmt.Sprintf("PRAGMA user_version = %d;\n", schemaguard.PinnedVersion)); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.Exec(seed); err != nil {
		t.Fatal(err)
	}
	if err := rw.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return dir, ro
}
