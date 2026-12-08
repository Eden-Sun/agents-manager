package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schemaguard"
)

func shadowCopyOf(t *testing.T, live string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), FileName)
	src, err := sql.Open("sqlite", "file:"+Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + dst + "'"); err != nil {
		t.Fatal(err)
	}
	return dst
}

func openROForTest(t *testing.T, dir string) *sql.DB {
	t.Helper()
	ro, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	return ro
}

func openShadowForTest(t *testing.T, shadow, live string) *sql.DB {
	t.Helper()
	sh, err := OpenShadowRW(shadow, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sh.Close() })
	return sh
}

func TestOpenShadowRWRefusesARelativePath(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	if _, err := OpenShadowRW(FileName, live); err == nil {
		t.Fatal("a relative shadow path must be refused")
	}
}

func TestOpenShadowRWRefusesAMissingFileAndCreatesNothing(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	missing := filepath.Join(t.TempDir(), FileName)
	if _, err := OpenShadowRW(missing, live); err == nil {
		t.Fatal("expected an error for a missing shadow database")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("OpenShadowRW must not create the file, stat err = %v", err)
	}
}

func TestOpenShadowRWRefusesTheLiveDatabaseItself(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	if _, err := OpenShadowRW(Path(live), live); err == nil {
		t.Fatal("the live database must never be opened as a shadow")
	}
}

func TestOpenShadowRWRefusesAFileInsideTheLiveDir(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sub := filepath.Join(live, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(sub, FileName)
	if err := os.Link(Path(live), inside); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenShadowRW(inside, live); err == nil || !strings.Contains(err.Error(), "正式資料目錄") {
		t.Fatalf("a shadow inside the live data dir must be refused, got %v", err)
	}
}

func TestOpenShadowRWRefusesASymlinkIntoTheLiveDir(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	link := filepath.Join(t.TempDir(), FileName)
	if err := os.Symlink(Path(live), link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenShadowRW(link, live); err == nil {
		t.Fatal("a symlink that resolves into the live dir must be refused")
	}
}

func TestOpenShadowRWRefusesAHardLinkOfTheLiveDatabase(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	link := filepath.Join(t.TempDir(), FileName)
	if err := os.Link(Path(live), link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenShadowRW(link, live); err == nil {
		t.Fatal("a hard link to the live database must be refused")
	}
}

func TestOpenShadowRWRefusesAPathOutsideTheTempDir(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	shadow := shadowCopyOf(t, live)
	t.Setenv("TMPDIR", t.TempDir())
	if _, err := OpenShadowRW(shadow, live); err == nil || !strings.Contains(err.Error(), "暫存目錄") {
		t.Fatalf("a shadow outside the temp dir must be refused, got %v", err)
	}
}

func TestOpenShadowRWOpensACopyAndOnlyTheShadowIsMarked(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sh := openShadowForTest(t, shadowCopyOf(t, live), live)
	if !IsShadow(sh) {
		t.Fatal("the shadow handle must be marked as shadow")
	}
	rw := openRWForTest(t, live)
	if IsShadow(rw) {
		t.Fatal("the formal RW handle must not be marked as shadow")
	}
}

func TestShadowAllowsCoreWritesThatTheFormalPoolRefuses(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sh := openShadowForTest(t, shadowCopyOf(t, live), live)
	ctx := context.Background()
	if _, err := sh.ExecContext(ctx, `INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/x', 'x', 't0')`); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.ExecContext(ctx, `INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('shadow-bot', 'p1', 'a', 'claude', 'h', 't0')`); err != nil {
		t.Fatalf("shadow must accept core-table writes: %v", err)
	}
	rw := openRWForTest(t, live)
	_, err := rw.ExecContext(ctx, `INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('formal-bot', 'p1', 'a', 'claude', 'h', 't0')`)
	if err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("formal pool must still refuse core-table writes, got %v", err)
	}
	ro := openROForTest(t, live)
	var n int
	if err := ro.QueryRow(`SELECT count(*) FROM bots WHERE id = 'shadow-bot'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("a shadow write must never reach the live database")
	}
	assertDatabaseIntact(t, live)
}

func TestShadowStillRefusesDDLAttachAndWritePragmas(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sh := openShadowForTest(t, shadowCopyOf(t, live), live)
	ctx := context.Background()
	for _, stmt := range []string{
		"CREATE TABLE shadow_extra (a INTEGER)",
		"DROP TABLE runs",
		"ATTACH ':memory:' AS m",
		"PRAGMA user_version = 1",
	} {
		_, err := sh.ExecContext(ctx, stmt)
		if err == nil || !strings.Contains(err.Error(), "not authorized") {
			t.Fatalf("shadow must refuse %q, got %v", stmt, err)
		}
	}
}

func TestNewCoreStoreRefusesAFormalHandle(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	rw := openRWForTest(t, live)
	if _, err := NewCoreStore(rw); !errors.Is(err, ErrNotShadowHandle) {
		t.Fatalf("CoreStore must refuse a formal handle, got %v", err)
	}
}

func TestCoreStoreRoundTripAndErrorClasses(t *testing.T) {
	live := makeDataDir(t, schemaguard.PinnedVersion)
	sh := openShadowForTest(t, shadowCopyOf(t, live), live)
	cs, err := NewCoreStore(sh)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := sh.ExecContext(ctx, `INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/x', 'x', 't0')`); err != nil {
		t.Fatal(err)
	}

	if err := cs.Insert(ctx, "bots", Row{"id": "b1", "project_id": "p1", "name": "a", "kind": "claude", "hook_token": "h", "created_at": "t0"}); err != nil {
		t.Fatal(err)
	}
	bot, ok, err := cs.Get(ctx, "bots", "b1")
	if err != nil || !ok {
		t.Fatalf("get bot: ok=%v err=%v", ok, err)
	}
	if bot["name"] != "a" || bot["args_json"] != "[]" || bot["deleted_at"] != nil {
		t.Fatalf("bot row = %#v", bot)
	}
	if _, ok, err := cs.Get(ctx, "bots", "missing"); err != nil || ok {
		t.Fatalf("missing row must be (absent, nil): ok=%v err=%v", ok, err)
	}

	if err := cs.Insert(ctx, "conversations", Row{"id": "c1", "bot_id": "b1", "created_at": "t0"}); err != nil {
		t.Fatal(err)
	}
	if err := cs.Insert(ctx, "runs", Row{"id": "r1", "bot_id": "b1", "state": "running", "started_at": "t0"}); err != nil {
		t.Fatal(err)
	}
	if err := cs.Insert(ctx, "turns", Row{"id": "t1", "conversation_id": "c1", "run_id": "r1", "origin": "web", "status": "in_flight", "created_at": "t0"}); err != nil {
		t.Fatal(err)
	}
	if err := cs.Insert(ctx, "messages", Row{"id": "m1", "conversation_id": "c1", "turn_id": "t1", "role": "user", "content": "hi", "source": "web", "created_at": "t0"}); err != nil {
		t.Fatal(err)
	}

	if ok, err := cs.Update(ctx, "runs", "r1", Row{"state": "stopped", "ended_at": "t9"}); err != nil || !ok {
		t.Fatalf("update run: ok=%v err=%v", ok, err)
	}
	run, _, _ := cs.Get(ctx, "runs", "r1")
	if run["state"] != "stopped" || run["ended_at"] != "t9" || run["agent_status"] != "unknown" {
		t.Fatalf("run after update = %#v", run)
	}
	if ok, err := cs.Update(ctx, "runs", "nope", Row{"state": "stopped"}); err != nil || ok {
		t.Fatalf("update of a missing row must be (false, nil): ok=%v err=%v", ok, err)
	}

	if ok, err := cs.Delete(ctx, "messages", "m1"); err != nil || !ok {
		t.Fatalf("delete message: ok=%v err=%v", ok, err)
	}
	if _, ok, _ := cs.Get(ctx, "messages", "m1"); ok {
		t.Fatal("deleted row still readable")
	}

	err = cs.Insert(ctx, "bots", Row{"id": "b1", "project_id": "p1", "name": "b", "kind": "claude", "hook_token": "h", "created_at": "t0"})
	if SQLiteCode(err) != SQLiteConstraint {
		t.Fatalf("duplicate primary key must be a constraint error, got %v", err)
	}
	err = cs.Insert(ctx, "runs", Row{"id": "r2", "bot_id": "b1", "state": "bogus", "started_at": "t0"})
	if SQLiteCode(err) != SQLiteConstraint {
		t.Fatalf("CHECK violation must be a constraint error, got %v", err)
	}
	if err := cs.Insert(ctx, "projects", Row{"id": "p2"}); !errors.Is(err, ErrNotCoreTable) {
		t.Fatalf("non-core table must be refused, got %v", err)
	}
	if _, _, err := cs.Get(ctx, "projects", "p1"); !errors.Is(err, ErrNotCoreTable) {
		t.Fatalf("non-core read must be refused, got %v", err)
	}
	if _, err := cs.Update(ctx, "bots", "b1", Row{"id": "b9"}); err == nil {
		t.Fatal("update must not change the primary key")
	}
	if err := cs.Insert(ctx, "bots", Row{"name": "no-id"}); err == nil {
		t.Fatal("insert without id must be refused")
	}
	assertDatabaseIntact(t, live)
}
