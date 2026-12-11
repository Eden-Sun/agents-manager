package testdb

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const rwPragmas = "?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"

var (
	templateMu sync.Mutex
	template   []byte
)

func loadTemplate() ([]byte, error) {
	templateMu.Lock()
	defer templateMu.Unlock()
	if template != nil {
		return template, nil
	}
	built, err := buildTemplate()
	if err != nil {
		return nil, err
	}
	template = built
	return template, nil
}

func seedInto(path, seed string) error {
	rw, err := sql.Open("sqlite", "file:"+path+rwPragmas)
	if err != nil {
		return err
	}
	rw.SetMaxOpenConns(1)
	_, err = rw.Exec(seed)
	return errors.Join(err, rw.Close())
}

func init() { db.SetOpenBudget(0) }

func buildTemplate() ([]byte, error) {
	_, self, _, _ := runtime.Caller(0)
	fresh, err := os.ReadFile(filepath.Join(filepath.Dir(self), "..", "schemaguard", "fresh.sql"))
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "testdb-template-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	rw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=foreign_keys(1)&_pragma=journal_mode(DELETE)")
	if err != nil {
		return nil, err
	}
	rw.SetMaxOpenConns(1)
	_, err = rw.Exec(string(fresh))
	if err == nil {
		_, err = rw.Exec(fmt.Sprintf("PRAGMA user_version = %d;\n", schemaguard.PinnedVersion))
	}
	if err = errors.Join(err, rw.Close()); err != nil {
		return nil, err
	}
	return os.ReadFile(db.Path(dir))
}

func Fresh(t *testing.T, seed string) (string, *sql.DB) {
	t.Helper()
	tpl, err := loadTemplate()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(db.Path(dir), tpl, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedInto(db.Path(dir), seed); err != nil {
		t.Fatal(err)
	}
	ro, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return dir, ro
}
