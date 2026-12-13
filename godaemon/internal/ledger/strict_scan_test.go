package ledger

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestScanRejectsBlobAndBadUTF8LikeSqlx(t *testing.T) {
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cols := strings.Split("'l1','p1',1,NULL,NULL,1,'title','untriaged','manager',NULL,NULL,NULL,NULL,'','',NULL,NULL,NULL,NULL,NULL,1,NULL,NULL,NULL,0,'t','t'", ",")
	scan := func(c []string) (Item, error) {
		return Scan(conn.QueryRow("SELECT " + strings.Join(c, ",")))
	}
	if it, err := scan(cols); err != nil || it.Title != "title" {
		t.Fatalf("good row = %+v, %v", it, err)
	}
	for _, bad := range []struct {
		col int
		lit string
	}{{6, "X'7469746C65'"}, {6, "CAST(X'FF' AS TEXT)"}, {9, "X'62'"}, {2, "'1'"}} {
		c := append([]string(nil), cols...)
		c[bad.col] = bad.lit
		if _, err := scan(c); !errors.Is(err, db.ErrColumnDecode) {
			t.Fatalf("column %d = %s: got %v, want ErrColumnDecode", bad.col, bad.lit, err)
		}
	}
}
