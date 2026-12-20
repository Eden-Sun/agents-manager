package db

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const rustWriterEnv = "AM_P2_RUST_WRITER"

const stressSecsEnv = "AM_P2_STRESS_SECS"

const stressYieldEnv = "AM_P2_YIELD_MS"

const stressMaxWait = 2 * time.Second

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

func stressYield(t *testing.T) {
	t.Helper()
	raw := os.Getenv(stressYieldEnv)
	if raw == "" {
		return
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		t.Fatalf("%s must be a non-negative integer (ms), got %q", stressYieldEnv, raw)
	}
	prev := writeYield
	writeYield = time.Duration(n) * time.Millisecond
	t.Cleanup(func() { writeYield = prev })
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

type rustWriterReport struct {
	Tag   string  `json:"tag"`
	OK    int     `json:"ok"`
	Busy  int     `json:"busy"`
	Other int     `json:"other"`
	P50MS float64 `json:"p50_ms"`
	P95MS float64 `json:"p95_ms"`
	MaxMS float64 `json:"max_ms"`
}

type rustRun struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr *strings.Builder
	pipe   io.ReadCloser
}

func startRust(t *testing.T, bin, dir string, secs time.Duration, intervalMS int) *rustRun {
	t.Helper()
	cmd := exec.Command(bin, Path(dir), strconv.Itoa(int(secs/time.Second)), "rust", strconv.Itoa(intervalMS))
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Logf("rust writer pid %d (interval %dms)", cmd.Process.Pid, intervalMS)
	r := &rustRun{cmd: cmd, stdout: bufio.NewReader(pipe), stderr: &stderr, pipe: pipe}
	ready := make(chan string, 1)
	go func() {
		line, _ := r.stdout.ReadString('\n')
		ready <- strings.TrimSpace(line)
	}()
	select {
	case line := <-ready:
		if line != "ready" {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("rust writer did not report ready, got %q; stderr: %s", line, stderr.String())
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal("rust writer did not start within 30s")
	}
	return r
}

func (r *rustRun) finish(t *testing.T) rustWriterReport {
	t.Helper()
	rest, err := io.ReadAll(r.stdout)
	if err != nil {
		_ = r.cmd.Process.Kill()
		t.Fatal(err)
	}
	if err := r.cmd.Wait(); err != nil {
		t.Fatalf("rust writer: %v\nstderr: %s", err, r.stderr.String())
	}
	var rep rustWriterReport
	if err := json.Unmarshal(bytes.TrimSpace(rest), &rep); err != nil {
		t.Fatalf("rust writer report: %v\nstdout: %s\nstderr: %s", err, rest, r.stderr.String())
	}
	return rep
}

func runDualWriters(t *testing.T, intervalMS int, defaultSecs int) (writerResult, rustWriterReport, string) {
	t.Helper()
	bin := os.Getenv(rustWriterEnv)
	if bin == "" {
		t.Skipf("設 %s=<p2_write_stress 執行檔> 才跑雙行程壓測", rustWriterEnv)
	}
	stressYield(t)
	secs := stressSeconds(t, defaultSecs)
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw, err := OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	rust := startRust(t, bin, dir, secs, intervalMS)
	goTotal := runGoWriters(rw, time.Now().Add(secs), 4)
	report := rust.finish(t)
	if got := countPrefix(t, dir, "go-"); got != goTotal.ok {
		t.Fatalf("go committed %d, rows on disk %d", goTotal.ok, got)
	}
	if got := countPrefix(t, dir, "rust-"); got != report.OK {
		t.Fatalf("rust committed %d, rows on disk %d", report.OK, got)
	}
	assertDatabaseIntact(t, dir)
	return goTotal, report, dir
}

func TestConcurrentGoAndRustProcessesWriteTheSameDatabase(t *testing.T) {
	t.Parallel()
	goTotal, rust, _ := runDualWriters(t, 0, 10)
	goStats := statsOf(goTotal.latencies)
	t.Logf("go:   ok=%d budget=%d busy=%d other=%d %s", goTotal.ok, goTotal.budget, goTotal.busy, goTotal.other, goStats)
	t.Logf("rust: ok=%d busy=%d other=%d p50=%.2fms p95=%.2fms max=%.2fms", rust.OK, rust.Busy, rust.Other, rust.P50MS, rust.P95MS, rust.MaxMS)
	if goTotal.busy != 0 || goTotal.other != 0 || rust.Busy != 0 || rust.Other != 0 {
		t.Fatalf("SQLITE_BUSY／其他錯誤：go busy=%d other=%d first=%v；rust busy=%d other=%d",
			goTotal.busy, goTotal.other, goTotal.firstErr, rust.Busy, rust.Other)
	}
	if goTotal.ok == 0 || rust.OK == 0 {
		t.Fatalf("both sides must commit: go=%d rust=%d", goTotal.ok, rust.OK)
	}
	if time.Duration(rust.MaxMS*float64(time.Millisecond)) > stressMaxWait {
		t.Fatalf("rust max write latency %.2fms exceeds %v", rust.MaxMS, stressMaxWait)
	}
}

func TestRustWriterEvery5msSurvivesAGoBurst(t *testing.T) {
	t.Parallel()
	goTotal, rust, _ := runDualWriters(t, 5, 10)
	t.Logf("go:   ok=%d budget=%d busy=%d other=%d %s", goTotal.ok, goTotal.budget, goTotal.busy, goTotal.other, statsOf(goTotal.latencies))
	t.Logf("rust: ok=%d busy=%d other=%d p50=%.2fms p95=%.2fms max=%.2fms", rust.OK, rust.Busy, rust.Other, rust.P50MS, rust.P95MS, rust.MaxMS)
	if goTotal.busy != 0 || goTotal.other != 0 || goTotal.budget != 0 || rust.Busy != 0 || rust.Other != 0 {
		t.Fatalf("contention errors: go busy=%d other=%d budget=%d first=%v; rust busy=%d other=%d",
			goTotal.busy, goTotal.other, goTotal.budget, goTotal.firstErr, rust.Busy, rust.Other)
	}
	if goStats := statsOf(goTotal.latencies); goStats.Max > stressMaxWait+writeYield {
		t.Fatalf("go max write latency %v exceeds %v", goStats.Max, stressMaxWait)
	}
	if time.Duration(rust.MaxMS*float64(time.Millisecond)) > stressMaxWait {
		t.Fatalf("rust max wait %.2fms exceeds %v", rust.MaxMS, stressMaxWait)
	}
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
