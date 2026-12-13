package supervisorinbox

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestScanAssignmentRejectsBlobAndBadUTF8LikeSqlx(t *testing.T) {
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cols := strings.Split("'a1','s1',NULL,'b1','c1',NULL,'text','queued',NULL,NULL,NULL,0,NULL,'t','t',NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,0,NULL,1,NULL,0,NULL,NULL,NULL,0", ",")
	scan := func(c []string) (Assignment, error) {
		return ScanAssignment(conn.QueryRow("SELECT " + strings.Join(c, ",")))
	}
	if a, err := scan(cols); err != nil || a.Text != "text" || a.ExpectsReview != 1 {
		t.Fatalf("good row = %+v, %v", a, err)
	}
	for _, bad := range []struct {
		col int
		lit string
	}{{6, "X'74657874'"}, {6, "CAST(X'FF' AS TEXT)"}, {25, "X'5B5D'"}, {26, "'1'"}} {
		c := append([]string(nil), cols...)
		c[bad.col] = bad.lit
		if _, err := scan(c); !errors.Is(err, db.ErrColumnDecode) {
			t.Fatalf("column %d = %s: got %v, want ErrColumnDecode", bad.col, bad.lit, err)
		}
	}
}
