package dboptimize

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func ownerPool(t *testing.T) *sql.DB {
	t.Helper()
	dir, ro := testdb.Fresh(t, "")
	ro.Close()
	pool, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { pool.Close() })
	return pool
}

func TestOptimizeCapsTheAnalysisOnTheConnectionItUses(t *testing.T) {
	t.Parallel()
	pool := ownerPool(t)
	if err := Optimize(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	var limit int
	if err := pool.QueryRow("PRAGMA analysis_limit").Scan(&limit); err != nil {
		t.Fatal(err)
	}
	if limit != 1000 {
		t.Fatalf("analysis_limit = %d, want 1000", limit)
	}
}

func TestOptimizeAnalyzesATableThatHasNoStatisticsYet(t *testing.T) {
	t.Parallel()
	pool := ownerPool(t)
	ctx := context.Background()
	if _, err := pool.Exec("CREATE TABLE opt_probe (id INTEGER PRIMARY KEY, k TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("CREATE INDEX opt_probe_k ON opt_probe(k)"); err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		if _, err := pool.Exec("INSERT INTO opt_probe (k) VALUES (?)", fmt.Sprintf("k%d", i%37)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec("DELETE FROM sqlite_stat1 WHERE tbl = 'opt_probe'"); err != nil && !strings.Contains(err.Error(), "no such table") {
		t.Fatal(err)
	}
	if err := Optimize(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow("SELECT COUNT(*) FROM sqlite_stat1 WHERE tbl = 'opt_probe'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("PRAGMA optimize left a never-analyzed table without statistics")
	}
}

func TestTheGuardedWritePoolRefusesOptimizeSoTheOwnerPoolMustRunIt(t *testing.T) {
	t.Parallel()
	dir, ro := testdb.Fresh(t, "")
	ro.Close()
	pool, err := db.OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Optimize(context.Background(), pool); err == nil {
		t.Fatal("OpenRW 的 authorizer 拒絕帶參數的 PRAGMA；這裡變了就要重看 dboptimize 該拿哪個連線池")
	}
}

type steps struct {
	waits chan time.Duration
	goOn  chan bool
}

func newSteps() *steps { return &steps{waits: make(chan time.Duration), goOn: make(chan bool)} }

func (s *steps) wait(ctx context.Context, d time.Duration) bool {
	select {
	case s.waits <- d:
	case <-ctx.Done():
		return false
	}
	select {
	case ok := <-s.goOn:
		return ok
	case <-ctx.Done():
		return false
	}
}

func TestTheLoopOptimizesAtStartupThenOncePerDay(t *testing.T) {
	t.Parallel()
	r := New(ownerPool(t), nil)
	calls := make(chan struct{}, 8)
	r.optimize = func(context.Context, *sql.DB) error { calls <- struct{}{}; return nil }
	s := newSteps()
	r.wait = s.wait
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	if d := <-s.waits; d != 24*time.Hour {
		t.Fatalf("first wait %v, want 24h", d)
	}
	if len(calls) != 1 {
		t.Fatalf("optimize must run once before the first wait, ran %d", len(calls))
	}
	s.goOn <- true
	if d := <-s.waits; d != 24*time.Hour {
		t.Fatalf("second wait %v", d)
	}
	if len(calls) != 2 {
		t.Fatalf("optimize must run again after a day, ran %d", len(calls))
	}
	cancel()
	<-done
}

func TestAFailedOptimizeIsLoggedAndTheLoopKeepsGoing(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	r := New(ownerPool(t), slog.New(slog.NewTextHandler(&buf, nil)))
	r.optimize = func(context.Context, *sql.DB) error { return errors.New("disk on fire") }
	s := newSteps()
	r.wait = s.wait
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	<-s.waits
	if !strings.Contains(buf.String(), "PRAGMA optimize failed") || !strings.Contains(buf.String(), "disk on fire") {
		t.Fatalf("log: %s", buf.String())
	}
	cancel()
	<-done
}

func TestTheLoopIsTrackedAndStopsAtShutdown(t *testing.T) {
	t.Parallel()
	bg := appstate.NewBackground()
	pool := ownerPool(t)
	r := New(pool, nil)
	s := newSteps()
	r.wait = s.wait
	bg.SpawnRestartable("sqlite optimize", r.Run)
	<-s.waits
	var limit int
	if err := pool.QueryRow("PRAGMA analysis_limit").Scan(&limit); err != nil {
		t.Fatal(err)
	}
	if limit != 1000 {
		t.Fatalf("New must run the real Optimize before the first wait; analysis_limit = %d", limit)
	}
	if got := bg.Unfinished(); len(got) != 1 || got[0] != "sqlite optimize" {
		t.Fatalf("tracked: %v", got)
	}
	bg.Stop()
	if left := bg.WaitFor(5 * time.Second); len(left) != 0 {
		t.Fatalf("still running after shutdown: %v", left)
	}
}
