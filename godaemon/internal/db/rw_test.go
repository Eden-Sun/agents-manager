package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

const rustWriterEnv = "AM_P2_RUST_WRITER"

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
	dir := t.TempDir()
	if _, err := OpenRW(dir); err == nil {
		t.Fatal("expected an error for a missing database")
	}
	if _, err := os.Stat(Path(dir)); !os.IsNotExist(err) {
		t.Fatalf("OpenRW must not create the file, stat err = %v", err)
	}
}

func TestOpenRWRefusesAVersionMismatch(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion-1)
	_, err := OpenRW(dir)
	if err == nil || !strings.Contains(err.Error(), "schema 版本") {
		t.Fatalf("expected a version refusal, got %v", err)
	}
}

func TestRWDSNIsPinnedToImmediateTransactionsAndWAL(t *testing.T) {
	dsn, err := RWDSN("/tmp/a.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"mode=rw",
		"_txlock=immediate",
		"busy_timeout(10000)",
		"foreign_keys(1)",
		"synchronous(FULL)",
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
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	if got := rw.Stats().MaxOpenConnections; got != maxWriteConns {
		t.Fatalf("MaxOpenConnections = %d, want %d", got, maxWriteConns)
	}
	ctx := context.Background()
	c, err := rw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	want := map[string]string{
		"foreign_keys": "1",
		"busy_timeout": "10000",
		"synchronous":  "2",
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
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := context.Background()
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
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := context.Background()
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
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, dir)
	ctx := context.Background()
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
	ctx := context.Background()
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
	ok, busy517, busy5, other int
	firstErr                  error
}

func (r *writerResult) add(err error) {
	switch code := SQLiteCode(err); {
	case err == nil:
		r.ok++
	case code == SQLiteBusySnapshot:
		r.busy517++
	case code == SQLiteBusy:
		r.busy5++
	default:
		r.other++
	}
	if err != nil && r.firstErr == nil {
		r.firstErr = err
	}
}

func runGoWriter(rw *sql.DB, id int, until time.Time) writerResult {
	var r writerResult
	ctx := context.Background()
	for i := 0; time.Now().Before(until); i++ {
		key := fmt.Sprintf("go-%d-%d", id, i)
		r.add(WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM quota_cache").Scan(&n); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, '{}', ?)", key, strconv.Itoa(i))
			return err
		}))
	}
	return r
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
		total.busy517 += r.busy517
		total.busy5 += r.busy5
		total.other += r.other
		if total.firstErr == nil {
			total.firstErr = r.firstErr
		}
	}
	return total
}

func TestConcurrentGoWritersKeepEveryCommit(t *testing.T) {
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw, err := OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	total := runGoWriters(rw, time.Now().Add(stressSeconds(t, 3)), 4)
	rw.Close()
	if total.busy517 != 0 || total.busy5 != 0 || total.other != 0 {
		t.Fatalf("go writers: 517=%d busy=%d other=%d first=%v", total.busy517, total.busy5, total.other, total.firstErr)
	}
	if total.ok == 0 {
		t.Fatal("no writes committed")
	}
	if got := countPrefix(t, dir, "go-"); got != total.ok {
		t.Fatalf("committed %d, rows on disk %d", total.ok, got)
	}
	assertDatabaseIntact(t, dir)
	t.Logf("go-only: committed=%d", total.ok)
}

type rustWriterReport struct {
	Tag   string `json:"tag"`
	OK    int    `json:"ok"`
	Busy  int    `json:"busy"`
	Other int    `json:"other"`
}

func TestConcurrentGoAndRustProcessesWriteTheSameDatabase(t *testing.T) {
	bin := os.Getenv(rustWriterEnv)
	if bin == "" {
		t.Skipf("設 %s=<p2_write_stress 執行檔> 才跑雙行程壓測", rustWriterEnv)
	}
	secs := stressSeconds(t, 10)
	dir := makeDataDir(t, schemaguard.PinnedVersion)
	rw, err := OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}

	var rustOut, rustErr bytes.Buffer
	cmd := exec.Command(bin, Path(dir), strconv.Itoa(int(secs/time.Second)), "rust")
	cmd.Stdout = &rustOut
	cmd.Stderr = &rustErr
	if err := cmd.Start(); err != nil {
		rw.Close()
		t.Fatal(err)
	}
	t.Logf("rust writer pid %d", cmd.Process.Pid)
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	goTotal := runGoWriters(rw, time.Now().Add(secs), 4)
	rw.Close()

	waited = true
	if err := cmd.Wait(); err != nil {
		t.Fatalf("rust writer: %v\nstderr: %s", err, rustErr.String())
	}
	var rust rustWriterReport
	if err := json.Unmarshal(bytes.TrimSpace(rustOut.Bytes()), &rust); err != nil {
		t.Fatalf("rust writer report: %v\nstdout: %s\nstderr: %s", err, rustOut.String(), rustErr.String())
	}
	t.Logf("go: ok=%d 517=%d busy=%d other=%d", goTotal.ok, goTotal.busy517, goTotal.busy5, goTotal.other)
	t.Logf("rust: ok=%d busy=%d other=%d", rust.OK, rust.Busy, rust.Other)
	if goTotal.busy517 != 0 || goTotal.busy5 != 0 || goTotal.other != 0 || rust.Busy != 0 || rust.Other != 0 {
		t.Fatalf("contention errors: go 517=%d busy=%d other=%d first=%v; rust busy=%d other=%d",
			goTotal.busy517, goTotal.busy5, goTotal.other, goTotal.firstErr, rust.Busy, rust.Other)
	}
	if goTotal.ok == 0 || rust.OK == 0 {
		t.Fatalf("both sides must commit: go=%d rust=%d", goTotal.ok, rust.OK)
	}
	if got := countPrefix(t, dir, "go-"); got != goTotal.ok {
		t.Fatalf("go committed %d, rows on disk %d", goTotal.ok, got)
	}
	if got := countPrefix(t, dir, "rust-"); got != rust.OK {
		t.Fatalf("rust committed %d, rows on disk %d", rust.OK, got)
	}
	assertDatabaseIntact(t, dir)
}
