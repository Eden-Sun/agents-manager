package schedules

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestScheduleAndOccurrenceScansRejectBlobAndBadUTF8LikeSqlx(t *testing.T) {
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, tc := range []struct {
		name string
		cols string
		bad  []int
		scan func(*sql.Row) error
	}{
		{"schedule", "'s1','p1','b1','name','prompt','once','UTC','{}',NULL,1,0,'none',0,0,0,0,0,1,NULL,NULL,'t','t',NULL,NULL", []int{3, 7, 9},
			func(r *sql.Row) error { _, err := scanSchedule(r); return err }},
		{"occurrence", "'o1','s1','schedule','t',0,'b1','prompt',NULL,NULL,'pending',NULL,0,NULL,NULL,NULL,NULL,NULL,NULL,0,NULL,NULL,NULL,NULL,'t','t'", []int{6, 9, 22},
			func(r *sql.Row) error { _, err := scanOccurrence(r); return err }},
	} {
		cols := strings.Split(tc.cols, ",")
		if err := tc.scan(conn.QueryRow("SELECT " + strings.Join(cols, ","))); err != nil {
			t.Fatalf("%s good row: %v", tc.name, err)
		}
		for _, col := range tc.bad {
			for _, lit := range []string{"X'78'", "CAST(X'FF' AS TEXT)"} {
				c := append([]string(nil), cols...)
				c[col] = lit
				if err := tc.scan(conn.QueryRow("SELECT " + strings.Join(c, ","))); !errors.Is(err, db.ErrColumnDecode) {
					t.Fatalf("%s column %d = %s: got %v, want ErrColumnDecode", tc.name, col, lit, err)
				}
			}
		}
	}
}
