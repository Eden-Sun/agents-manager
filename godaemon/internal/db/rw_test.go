package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const stressSecsEnv = "AM_P2_STRESS_SECS"

func stressSeconds(t *testing.T, fallback int) time.Duration {
	t.Helper()
	raw := os.Getenv(stressSecsEnv)
	if raw == "" {
		return time.Duration(fallback) * time.Second
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		t.Fatalf("%s must be a positive integer, got %q", stressSecsEnv, raw)
	}
	return time.Duration(n) * time.Second
}

func openRWForTest(t *testing.T, dir string) *sql.DB {
	t.Helper()
	rw, err := OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return rw
}

func TestOpenRWRefusesAMissingFileAndCreatesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := OpenRW(dir); err == nil {
		t.Fatal("expected an error for a missing database")
	}
	if _, err := os.Stat(Path(dir)); !os.IsNotExist(err) {
		t.Fatalf("OpenRW must not create the file, stat err = %v", err)
	}
}

func TestOpenRWRefusesAVersionMismatch(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion-1)
	_, err := OpenRW(dir)
	if err == nil || !strings.Contains(err.Error(), "schema 版本") {
		t.Fatalf("expected a version refusal, got %v", err)
	}
}

func TestRWDSNIsPinnedToImmediateTransactionsAndWAL(t *testing.T) {
	t.Parallel()
	dsn, err := RWDSN("/tmp/a.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"mode=rw",
		"_txlock=immediate",
		"busy_timeout(10000)",
		"foreign_keys(1)",
		"synchronous(NORMAL)",
		"journal_mode(WAL)",
		"mmap_size(1073741824)",
	} {
		if !strings.Contains(dsn, want) {
			t.Fatalf("RW DSN missing %s: %s", want, dsn)
		}
	}
	if strings.Contains(dsn, "query_only") || strings.Contains(dsn, "mode=ro") {
		t.Fatalf("RW DSN must not be read-only: %s", dsn)
	}
	if _, err := RWDSN("/tmp/a?b.sqlite3"); err == nil {
		t.Fatal("expected a path containing ? to be rejected")
	}
}

func TestRWPoolHasOneConnectionWithTheWritePragmas(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	if got := rw.Stats().MaxOpenConnections; got != maxWriteConns {
		t.Fatalf("MaxOpenConnections = %d, want %d", got, maxWriteConns)
	}
	ctx := testContext()
	c, err := rw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	want := map[string]string{
		"foreign_keys": "1",
		"busy_timeout": "10000",
		"synchronous":  "1",
		"mmap_size":    "1073741824",
		"journal_mode": "wal",
	}
	for pragma, expect := range want {
		var got string
		if err := c.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != expect {
			t.Fatalf("PRAGMA %s = %q, want %q", pragma, got, expect)
		}
	}
}

func TestForbiddenTablesRejectEveryWrite(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := testContext()
	for table := range forbiddenWriteTables {
		for _, stmt := range []string{
			"DELETE FROM " + table,
			"UPDATE " + table + " SET rowid = rowid",
			"INSERT INTO " + table + " SELECT * FROM " + table,
		} {
			_, err := rw.ExecContext(ctx, stmt)
			if err == nil || !strings.Contains(err.Error(), "not authorized") {
				t.Fatalf("write to forbidden table was not refused: %s: %v", stmt, err)
			}
		}
		var n int
		if err := rw.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("reads from %s must stay allowed: %v", table, err)
		}
	}
}

func TestDDLAndWritePragmasAreRefused(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := testContext()
	for _, stmt := range []string{
		"CREATE TABLE probe (a INTEGER)",
		"CREATE INDEX probe_idx ON quota_cache (updated_at)",
		"DROP TABLE quota_cache",
		"ALTER TABLE quota_cache ADD COLUMN extra TEXT",
		"PRAGMA user_version = 999",
		"PRAGMA journal_mode = DELETE",
	} {
		if _, err := rw.ExecContext(ctx, stmt); err == nil || !strings.Contains(err.Error(), "not authorized") {
			t.Fatalf("statement was not refused: %s: %v", stmt, err)
		}
	}
	var version int64
	if err := rw.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("reading user_version must stay allowed: %v", err)
	}
	if version != schemaguard.PinnedVersion {
		t.Fatalf("user_version = %d after refused writes, want %d", version, schemaguard.PinnedVersion)
	}
}

func TestAllowedWriteCommitsAndRollbackDiscards(t *testing.T) {
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := testContext()
	if _, err := rw.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('kept', '{}', 't')"); err != nil {
		t.Fatal(err)
	}
	boom := fmt.Errorf("boom")
	err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('dropped', '{}', 't')"); err != nil {
			return err
		}
		return boom
	})
	if err != boom {
		t.Fatalf("WithWriteTx must return fn's error, got %v", err)
	}
	if err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('committed', '{}', 't')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := rw.QueryRowContext(ctx, "SELECT count(*) FROM quota_cache WHERE key IN ('kept', 'committed', 'dropped')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("rows = %d, want 2 (kept, committed; dropped must roll back)", n)
	}
}

func TestWriterCommitsAreVisibleToTheReadOnlyPool(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	ro, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	rw := openRWForTest(t, dir)
	ctx := testContext()
	if err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('seen', '{}', 't')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := ro.QueryRowContext(ctx, "SELECT count(*) FROM quota_cache").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("read-only pool sees %d rows, want 1", n)
	}
}

type writerResult struct {
	ok, busy, snapshot, budget, other int
	firstErr                          error
	latencies                         []time.Duration
}

func (r *writerResult) add(err error, d time.Duration) {
	r.latencies = append(r.latencies, d)
	switch code := SQLiteCode(err); {
	case err == nil:
		r.ok++
	case errors.Is(err, ErrWriteTxBudget):
		r.budget++
	case code == SQLiteBusy:
		r.busy++
		if SQLiteExtendedCode(err) == SQLiteBusySnapshot {
			r.snapshot++
		}
	default:
		r.other++
	}
	if err != nil && r.firstErr == nil {
		r.firstErr = err
	}
}

func runGoWriter(rw *sql.DB, id int, until time.Time) writerResult {
	var r writerResult
	ctx := testContext()
	for i := 0; time.Now().Before(until); i++ {
		key := fmt.Sprintf("go-%d-%d", id, i)
		began := time.Now()
		err := WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM quota_cache").Scan(&n); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, '{}', ?)", key, strconv.Itoa(i))
			return err
		})
		r.add(err, time.Since(began))
	}
	return r
}

func runGoWriters(rw *sql.DB, until time.Time, writers int) writerResult {
	results := make([]writerResult, writers)
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			results[id] = runGoWriter(rw, id, until)
		}(w)
	}
	wg.Wait()
	var total writerResult
	for _, r := range results {
		total.ok += r.ok
		total.busy += r.busy
		total.snapshot += r.snapshot
		total.budget += r.budget
		total.other += r.other
		total.latencies = append(total.latencies, r.latencies...)
		if total.firstErr == nil {
			total.firstErr = r.firstErr
		}
	}
	return total
}

type latencyStats struct {
	P50, P95, Max time.Duration
}

func statsOf(ds []time.Duration) latencyStats {
	if len(ds) == 0 {
		return latencyStats{}
	}
	sorted := append([]time.Duration(nil), ds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	rank := func(p float64) time.Duration {
		k := int(float64(len(sorted))*p + 0.999999)
		return sorted[min(max(k, 1), len(sorted))-1]
	}
	return latencyStats{P50: rank(0.50), P95: rank(0.95), Max: sorted[len(sorted)-1]}
}

func (s latencyStats) String() string {
	return fmt.Sprintf("p50=%.2fms p95=%.2fms max=%.2fms", ms(s.P50), ms(s.P95), ms(s.Max))
}

func ms(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func TestConcurrentGoWritersKeepEveryCommit(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw, err := OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	total := runGoWriters(rw, time.Now().Add(stressSeconds(t, 3)), 4)
	rw.Close()
	if total.busy != 0 || total.other != 0 {
		t.Fatalf("go writers: busy=%d other=%d first=%v", total.busy, total.other, total.firstErr)
	}
	if total.ok == 0 {
		t.Fatal("no writes committed")
	}
	if got := countPrefix(t, dir, "go-"); got != total.ok {
		t.Fatalf("committed %d, rows on disk %d", total.ok, got)
	}
	assertDatabaseIntact(t, dir)
	t.Logf("go-only: committed=%d %s", total.ok, statsOf(total.latencies))
}

func countPrefix(t *testing.T, dir, prefix string) int {
	t.Helper()
	ro, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var n int
	if err := ro.QueryRow("SELECT count(*) FROM quota_cache WHERE key LIKE ?", prefix+"%").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func assertDatabaseIntact(t *testing.T, dir string) {
	t.Helper()
	ro, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var check string
	if err := ro.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil {
		t.Fatal(err)
	}
	if check != "ok" {
		t.Fatalf("integrity_check = %q", check)
	}
	rows, err := ro.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign_key_check reported violations")
	}
}

func TestAWriteThatNeverBeganIsTypedApartFromItsOwnFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("1ns budget race: Windows timer does not fire before BEGIN completes")
	}
	t.Parallel()
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := testContext()
	ran := false
	err := WithWriteTx(WithWriteTxBudget(ctx, time.Nanosecond), rw, func(*sql.Tx) error { ran = true; return nil })
	if ran || !errors.Is(err, ErrWriteTxBegin) || !errors.Is(err, ErrWriteTxBudget) {
		t.Fatalf("an expired budget before BEGIN: ran=%v err=%v", ran, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err = WithWriteTx(cancelled, rw, func(*sql.Tx) error { ran = true; return nil })
	if ran || !errors.Is(err, ErrWriteTxBegin) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled caller before BEGIN: ran=%v err=%v", ran, err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- WithWriteTx(ctx, rw, func(*sql.Tx) error { close(entered); <-release; return nil })
	}()
	<-entered
	waiting, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	err = WithWriteTx(waiting, rw, func(*sql.Tx) error { ran = true; return nil })
	stop()
	close(release)
	if herr := <-held; herr != nil {
		t.Fatal(herr)
	}
	if ran || !errors.Is(err, ErrWriteTxBegin) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a caller that gave up waiting for the write lane: ran=%v err=%v", ran, err)
	}
	boom := errors.New("boom")
	if err := WithWriteTx(ctx, rw, func(*sql.Tx) error { return boom }); errors.Is(err, ErrWriteTxBegin) || err != boom {
		t.Fatalf("a failure inside the transaction is not a begin failure: %v", err)
	}
	err = WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES ('c', '{}', 't')")
		if err == nil {
			err = tx.Rollback()
		}
		return err
	})
	if err == nil || errors.Is(err, ErrWriteTxBegin) {
		t.Fatalf("a commit failure is not a begin failure: %v", err)
	}
}
