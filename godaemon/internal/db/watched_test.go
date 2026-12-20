package db_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func projectSeed(id string) string {
	return fmt.Sprintf("INSERT INTO projects(id,path,label,created_at) VALUES('%s','/%s','x','t');", id, id)
}

func execFile(t *testing.T, path, stmt string) {
	t.Helper()
	rw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	if _, err := rw.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

func setVersion(t *testing.T, dir string, v int64) {
	t.Helper()
	execFile(t, db.Path(dir), fmt.Sprintf("PRAGMA user_version = %d", v))
}

func replaceFile(t *testing.T, dir, seed string) {
	t.Helper()
	fresh, _ := testdb.Fresh(t, "")
	execFile(t, db.Path(fresh), seed+"; PRAGMA wal_checkpoint(TRUNCATE);")
	raw, err := os.ReadFile(db.Path(fresh))
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "restore.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{"-wal", "-shm"} {
		if err := os.Remove(db.Path(dir) + side); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if err := os.Rename(tmp, db.Path(dir)); err != nil {
		t.Fatal(err)
	}
}

func watch(t *testing.T, dir string) (*db.Watched, *atomic.Pointer[sql.DB]) {
	t.Helper()
	var pool atomic.Pointer[sql.DB]
	w := db.OpenWatched(dir, func(p *sql.DB) { pool.Store(p) })
	w.SetReopenEvery(5 * time.Millisecond)
	pool.Store(w.Pool())
	t.Cleanup(w.Close)
	return w, &pool
}

func enter(w *db.Watched) bool {
	leave, ok := w.Enter(context.Background())
	if ok {
		leave()
	}
	return ok
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("never happened: " + what)
}

func neverEnters(t *testing.T, w *db.Watched, why string) {
	t.Helper()
	for end := time.Now().Add(150 * time.Millisecond); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
		if enter(w) {
			t.Fatal("entered although " + why)
		}
	}
}

func onlyProject(t *testing.T, pool *sql.DB) string {
	t.Helper()
	var id string
	if err := pool.QueryRow("SELECT group_concat(id) FROM projects").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) lines(match string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for line := range strings.Lines(s.b.String()) {
		if strings.Contains(line, match) {
			n++
		}
	}
	return n
}

func captureLog(t *testing.T) *safeBuffer {
	t.Helper()
	out, before := &safeBuffer{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return out
}

func TestWatchedStopsOnAVersionChangeAndResumesWhenItComesBack(t *testing.T) {
	logs := captureLog(t)
	dir, _ := testdb.Fresh(t, projectSeed("p"))
	w, _ := watch(t, dir)
	if !enter(w) {
		t.Fatal("a matching database must be served")
	}
	for round := 1; round <= 2; round++ {
		setVersion(t, dir, schemaguard.PinnedVersion+1)
		if enter(w) {
			t.Fatal("the first request after the change must already be refused")
		}
		neverEnters(t, w, "the version differs")
		if got := logs.lines("level=WARN"); got != round {
			t.Fatalf("round %d: %d warnings, want one per change", round, got)
		}
		setVersion(t, dir, schemaguard.PinnedVersion)
		eventually(t, "resume after the version came back", func() bool { return enter(w) })
		if got := logs.lines("level=INFO"); got != round {
			t.Fatalf("round %d: %d recoveries logged, want one per change", round, got)
		}
	}
}

func TestWatchedRechecksTheSchemaBeforeResuming(t *testing.T) {
	dir, _ := testdb.Fresh(t, "")
	w, _ := watch(t, dir)
	setVersion(t, dir, schemaguard.PinnedVersion-1)
	if enter(w) {
		t.Fatal("the version differs")
	}
	execFile(t, db.Path(dir), fmt.Sprintf("ALTER TABLE projects RENAME COLUMN label TO label2; PRAGMA user_version = %d", schemaguard.PinnedVersion))
	neverEnters(t, w, "the schema drifted while the version was away")
	execFile(t, db.Path(dir), "ALTER TABLE projects RENAME COLUMN label2 TO label")
	eventually(t, "resume once the drift is gone", func() bool { return enter(w) })
}

func TestWatchedNeverServesTheReplacedFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("removing/replacing an open SQLite file (mmap) is not possible on Windows")
	}
	dir, _ := testdb.Fresh(t, projectSeed("old"))
	w, pool := watch(t, dir)
	if !enter(w) || onlyProject(t, pool.Load()) != "old" {
		t.Fatal("setup")
	}
	replaceFile(t, dir, projectSeed("new"))
	if enter(w) {
		t.Fatal("the first request after the rename must be refused")
	}
	eventually(t, "reopen the new file", func() bool { return enter(w) })
	if got := onlyProject(t, pool.Load()); got != "new" {
		t.Fatalf("read %q from the reopened pool", got)
	}
}

func TestWatchedRefusesAReplacementThatFailsTheSchemaCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("removing/replacing an open SQLite file (mmap) is not possible on Windows")
	}
	dir, _ := testdb.Fresh(t, projectSeed("old"))
	w, pool := watch(t, dir)
	first := pool.Load()
	replaceFile(t, dir, "ALTER TABLE projects RENAME COLUMN label TO label2;")
	neverEnters(t, w, "the new file has another schema")
	if pool.Load() != first {
		t.Fatal("a file that failed the check must not be published")
	}
	if err := os.Remove(db.Path(dir)); err != nil {
		t.Fatal(err)
	}
	neverEnters(t, w, "the file is gone")
	replaceFile(t, dir, projectSeed("good"))
	eventually(t, "reopen the good file", func() bool { return enter(w) })
	if got := onlyProject(t, pool.Load()); got != "good" {
		t.Fatalf("read %q", got)
	}
}

func TestWatchedStartsWithoutAUsableDatabaseAndRecovers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("renaming/removing an open SQLite file (mmap) is not possible on Windows")
	}
	for name, breakIt := range map[string]func(*testing.T, string){
		"missing file": func(t *testing.T, dir string) {
			if err := os.Rename(db.Path(dir), db.Path(dir)+".away"); err != nil {
				t.Fatal(err)
			}
		},
		"newer schema": func(t *testing.T, dir string) { setVersion(t, dir, schemaguard.PinnedVersion+1) },
		"not a database": func(t *testing.T, dir string) {
			if err := os.WriteFile(db.Path(dir), bytes.Repeat([]byte("junk"), 2048), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLog(t)
			dir, _ := testdb.Fresh(t, "")
			breakIt(t, dir)
			w, pool := watch(t, dir)
			if pool.Load() != nil {
				t.Fatal("no pool may be published")
			}
			neverEnters(t, w, name)
			if got := logs.lines("level=WARN"); got != 1 {
				t.Fatalf("%d warnings, want one", got)
			}
			replaceFile(t, dir, projectSeed("ok"))
			eventually(t, "recover", func() bool { return enter(w) })
			if got := onlyProject(t, pool.Load()); got != "ok" {
				t.Fatalf("read %q", got)
			}
		})
	}
}

func closedPool(pool *sql.DB) bool {
	err := pool.Ping()
	return err != nil && strings.Contains(err.Error(), "database is closed")
}

func TestARetiredPoolStaysOpenUntilEveryEarlierRequestLeaves(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("removing the WAL of an open SQLite pool is not possible on Windows")
	}
	dir, _ := testdb.Fresh(t, projectSeed("zero"))
	w, pool := watch(t, dir)
	zero := pool.Load()
	leaveOld, ok := w.Enter(context.Background())
	if !ok {
		t.Fatal("setup")
	}
	replaceFile(t, dir, projectSeed("one"))
	eventually(t, "first reopen", func() bool { return enter(w) })
	one := pool.Load()
	replaceFile(t, dir, projectSeed("two"))
	eventually(t, "second reopen", func() bool { return enter(w) })
	if onlyProject(t, zero) != "zero" || onlyProject(t, one) != "one" {
		t.Fatal("pools seen by the running request must stay readable")
	}
	leaveOld()
	leaveOld()
	if !closedPool(zero) || !closedPool(one) {
		t.Fatal("retired pools must close once the last earlier request left")
	}
	if got := onlyProject(t, pool.Load()); got != "two" {
		t.Fatalf("read %q", got)
	}
}

func TestTheWritePoolMovesToTheNewFileAndLeavesItsWALAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("removing the WAL of an open SQLite pool is not possible on Windows")
	}
	dir, _ := testdb.Fresh(t, projectSeed("old"))
	t.Cleanup(func() { db.CloseSharedRW(dir) })
	w, _ := watch(t, dir)
	leave, ok := w.Enter(context.Background())
	if !ok {
		t.Fatal("setup")
	}
	const draft = "INSERT INTO composer_drafts(key,text,rev,updated_at) VALUES('%s','x',1,'t')"
	oldRW, err := db.SharedRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldRW.Exec(fmt.Sprintf(draft, "before")); err != nil {
		t.Fatal(err)
	}
	replaceFile(t, dir, projectSeed("new"))
	eventually(t, "reopen", func() bool { return enter(w) })
	newRW, err := db.SharedRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	if newRW == oldRW {
		t.Fatal("writes would still go to the replaced file")
	}
	if _, err := newRW.Exec(fmt.Sprintf(draft, "after")); err != nil {
		t.Fatal(err)
	}
	walBefore, err := os.Stat(db.Path(dir) + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if err := oldRW.Ping(); err != nil {
		t.Fatalf("the running request still owns the old write pool: %v", err)
	}
	leave()
	if !closedPool(oldRW) {
		t.Fatal("the old write pool must close after the last request")
	}
	walAfter, err := os.Stat(db.Path(dir) + "-wal")
	if err != nil || !os.SameFile(walBefore, walAfter) || walAfter.Size() != walBefore.Size() {
		t.Fatalf("closing the old pool touched the new file's WAL: %v", err)
	}
	var keys string
	if err := w.Pool().QueryRow("SELECT group_concat(key) FROM composer_drafts").Scan(&keys); err != nil || keys != "after" {
		t.Fatalf("new file holds %q, %v", keys, err)
	}
}

func TestACancelledRequestDoesNotStopTheOthers(t *testing.T) {
	dir, _ := testdb.Fresh(t, "")
	w, _ := watch(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := w.Enter(ctx); ok {
		t.Fatal("a cancelled request cannot be verified")
	}
	if !enter(w) {
		t.Fatal("a cancelled request must not mark the database as bad")
	}
}

func TestRequestsDuringReplacementNeverSeeAClosedPool(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("removing the WAL of an open SQLite pool is not possible on Windows")
	}
	dir, _ := testdb.Fresh(t, projectSeed("g0"))
	w, pool := watch(t, dir)
	var served, refused atomic.Int64
	var generation atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	halt := sync.OnceFunc(func() { close(stop); wg.Wait() })
	defer halt()
	for range 12 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				floor := generation.Load()
				leave, ok := w.Enter(context.Background())
				if !ok {
					refused.Add(1)
					time.Sleep(time.Millisecond)
					continue
				}
				for range 3 {
					var id string
					if err := pool.Load().QueryRow("SELECT id FROM projects").Scan(&id); err != nil {
						t.Errorf("served request failed: %v", err)
					}
					var got int64
					if _, err := fmt.Sscanf(id, "g%d", &got); err != nil || got < floor {
						t.Errorf("read %q after generation %d was in place", id, floor)
					}
				}
				leave()
				served.Add(1)
			}
		})
	}
	const rounds = 8
	for i := int64(1); i <= rounds; i++ {
		target := served.Load() + 20
		eventually(t, "requests served between swaps", func() bool { return served.Load() >= target })
		replaceFile(t, dir, projectSeed(fmt.Sprintf("g%d", i)))
		generation.Store(i)
	}
	eventually(t, "the last file", func() bool { return enter(w) && onlyProject(t, pool.Load()) == fmt.Sprintf("g%d", rounds) })
	halt()
	if refused.Load() == 0 {
		t.Fatal("no request hit a swap; the test proves nothing")
	}
}
