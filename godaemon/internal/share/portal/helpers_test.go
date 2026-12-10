package portal

import (
	"database/sql"
	"net/http/httptest"
	"os"
	"testing"
)

func writeFile(p, s string) error { return os.WriteFile(p, []byte(s), 0o600) }

func newServer(t *testing.T, p *Portal) string {
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func holdWriter(t *testing.T, e *env) func() {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+e.path+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE projects SET label = label WHERE id = 'p1'"); err != nil {
		t.Fatal(err)
	}
	return func() {
		_ = tx.Rollback()
		_ = conn.Close()
	}
}
