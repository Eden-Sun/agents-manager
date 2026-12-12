package dboptimize

import (
	"context"
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestOptimizeOnTheMaintenanceConnectionAnalyzesAnIndexedTable(t *testing.T) {
	t.Parallel()
	dir, ro := testdb.Fresh(t, "")
	ro.Close()
	pool, err := db.OpenMaintenance(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	ctx := context.Background()
	if _, err := pool.ExecContext(ctx, "CREATE TABLE opt_probe (id INTEGER PRIMARY KEY, k TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, "CREATE INDEX opt_probe_k ON opt_probe(k)"); err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		if _, err := pool.ExecContext(ctx, "INSERT INTO opt_probe (k) VALUES (?)", fmt.Sprintf("k%d", i%37)); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM opt_probe WHERE k = ?", "k3").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if err := Optimize(ctx, pool); err != nil {
		t.Fatalf("Optimize on the maintenance connection failed: %v", err)
	}
	var stats int
	if err := pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_stat1 WHERE tbl = 'opt_probe'").Scan(&stats); err != nil {
		t.Fatal(err)
	}
	if stats == 0 {
		t.Fatal("PRAGMA optimize left opt_probe without sqlite_stat1 rows")
	}
}
