//go:build unix

package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func mustFile(t *testing.T, path string, size int64) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

func budgetSeed(ws string) string {
	return fmt.Sprintf(`
INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/tmp/p1','p1','t');
INSERT INTO projects (id, path, label, created_at) VALUES ('p2','/tmp/p2','p2','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('r1','p1','restricted','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('t1','p1','trusted','claude','tok','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('r1','restricted','%s','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('t1','trusted','/tmp/shared/t1','t');
`, ws)
}

func TestSandboxCountsWorkspaceInboxAndOutboxButNotSymlinkTargets(t *testing.T) {
	data := t.TempDir()
	ws := t.TempDir()
	mustMkdir(t, filepath.Join(ws, "inbox"))
	mustMkdir(t, filepath.Join(ws, "a", "b"))
	mustFile(t, filepath.Join(ws, "notes.md"), 1000)
	mustFile(t, filepath.Join(ws, "inbox", "up.bin"), 2000)
	mustFile(t, filepath.Join(ws, "a", "b", "deep.txt"), 300)
	outside := t.TempDir()
	mustFile(t, filepath.Join(outside, "huge.bin"), 50000)
	mustSymlink(t, filepath.Join(outside, "huge.bin"), filepath.Join(ws, "link-file"))
	mustSymlink(t, outside, filepath.Join(ws, "link-dir"))
	out := filepath.Join(data, "outbox", "BOT1")
	mustFile(t, filepath.Join(out, "card.png"), 4000)
	mustFile(t, filepath.Join(out, ".am-share-keep"), 7)

	m, err := MeasureLocal(data, ws, "BOT1")
	if err != nil {
		t.Fatal(err)
	}
	if m.WorkspaceBytes != 3300 || m.OutboxBytes != 4000 || m.Files != 4 {
		t.Fatalf("measured %+v", m)
	}
	if m.Full() || m.Truncated {
		t.Fatalf("small tree must not be full: %+v", m)
	}
}

func TestMissingWorkspaceIsZeroAndTheBudgetIsFullAtOneGiB(t *testing.T) {
	data := t.TempDir()
	m, err := MeasureLocal(data, filepath.Join(data, "no-such-folder"), "BOT2")
	if err != nil {
		t.Fatal(err)
	}
	if m != (Measured{}) {
		t.Fatalf("missing workspace must measure zero: %+v", m)
	}
	almost := Measured{WorkspaceBytes: SandboxMaxBytes - 1}
	if almost.Full() {
		t.Fatal("one byte under the budget is not full")
	}
	if !(Measured{WorkspaceBytes: almost.WorkspaceBytes, OutboxBytes: 1}).Full() {
		t.Fatal("workspace plus outbox reaching 1 GiB is full")
	}
}

func TestTreeDeeperThanTheWalkIsTruncatedAndCountsAsFull(t *testing.T) {
	data := t.TempDir()
	ws := t.TempDir()
	deep := ws
	for i := 1; i <= 33; i++ {
		deep = filepath.Join(deep, fmt.Sprintf("a%02d", i))
	}
	mustMkdir(t, deep)
	mustFile(t, filepath.Join(deep, "big.bin"), 1200*1024*1024)
	m, err := MeasureLocal(data, ws, "BOT4")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Truncated {
		t.Fatalf("%+v", m)
	}
	if m.Total() >= SandboxMaxBytes {
		t.Fatalf("the 33rd level is not seen, so the lower bound stays under the budget: %+v", m)
	}
	if !m.Full() {
		t.Fatal("a tree that cannot be fully measured counts as full")
	}
}

func TestSymlinkedOutboxIsRefusedNotMeasured(t *testing.T) {
	data := t.TempDir()
	elsewhere := t.TempDir()
	mustMkdir(t, filepath.Join(data, "outbox"))
	mustSymlink(t, elsewhere, filepath.Join(data, "outbox", "BOT3"))
	if _, err := MeasureLocal(data, filepath.Join(data, "ws"), "BOT3"); err == nil {
		t.Fatal("a symlinked outbox must be refused")
	}
}

func TestIsFullMeasuresTheRestrictedBotAndReusesAFreshValue(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	ws := filepath.Join(t.TempDir(), "r1")
	mustMkdir(t, ws)
	s, _ := testdb.ShadowStore(t, budgetSeed(ws))
	clearCached("r1")
	t.Cleanup(func() { clearCached("r1") })

	if full, err := IsFull(ctx, s, data, "r1"); err != nil || full {
		t.Fatalf("empty sandbox: %v %v", full, err)
	}
	mustFile(t, filepath.Join(ws, "big.bin"), int64(SandboxMaxBytes))
	clearCached("r1")
	if full, err := IsFull(ctx, s, data, "r1"); err != nil || !full {
		t.Fatalf("a 1 GiB sandbox is full: %v %v", full, err)
	}
	if err := os.Remove(filepath.Join(ws, "big.bin")); err != nil {
		t.Fatal(err)
	}
	if full, err := IsFull(ctx, s, data, "r1"); err != nil || !full {
		t.Fatalf("a full measurement is reused until FULL_RECHECK: %v %v", full, err)
	}
	clearCached("r1")
	if full, err := IsFull(ctx, s, data, "r1"); err != nil || full {
		t.Fatalf("after clearing, the emptied sandbox is not full: %v %v", full, err)
	}
}

func TestIsFullIsFalseForTrustedAndUnknownBots(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	s, _ := testdb.ShadowStore(t, budgetSeed(t.TempDir()))
	for _, id := range []string{"t1", "nobody"} {
		if full, err := IsFull(ctx, s, data, id); err != nil || full {
			t.Fatalf("%s is not a restricted share bot: %v %v", id, full, err)
		}
	}
}

func TestAnUnreadablePlaceFailsClosedAndKeepsTheLastMeasurement(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	ws := t.TempDir()
	s, shadow := testdb.ShadowStore(t, budgetSeed(ws))
	clearCached("r1")
	t.Cleanup(func() { clearCached("r1") })
	mustFile(t, filepath.Join(ws, "big.bin"), int64(SandboxMaxBytes))
	if full, err := IsFull(ctx, s, data, "r1"); err != nil || !full {
		t.Fatalf("seed measurement: %v %v", full, err)
	}
	last, _, _ := Cached("r1")

	raw, err := sql.Open("sqlite", "file:"+shadow)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("ALTER TABLE shared_bots RENAME TO shared_bots_away"); err != nil {
		t.Fatal(err)
	}
	if _, err := IsFull(ctx, s, data, "r1"); err != ErrUnavailable {
		t.Fatalf("unreadable place must not count as not full: %v", err)
	}
	if _, err := Refresh(ctx, s, data, "r1"); err == nil {
		t.Fatal("refresh must fail too")
	}
	if got, _, _ := Cached("r1"); got != last {
		t.Fatalf("a failed read must not overwrite the last value: %+v vs %+v", got, last)
	}
	if _, err := raw.Exec("ALTER TABLE shared_bots_away RENAME TO shared_bots"); err != nil {
		t.Fatal(err)
	}
}

func TestANonLocalHostFailsClosed(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	s, shadow := testdb.ShadowStore(t, budgetSeed(t.TempDir()))
	raw, err := sql.Open("sqlite", "file:"+shadow)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("UPDATE projects SET host = 'remote-a' WHERE id = 'p1'"); err != nil {
		t.Fatal(err)
	}
	if full, err := IsFull(ctx, s, data, "r1"); !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrNotWired) || full {
		t.Fatalf("a remote host is not measured here, so it fails closed: %v %v", full, err)
	}
}

func TestAMovedWorkspaceIsRemeasured(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	ws := t.TempDir()
	s, shadow := testdb.ShadowStore(t, budgetSeed(ws))
	clearCached("r1")
	t.Cleanup(func() { clearCached("r1") })
	mustFile(t, filepath.Join(ws, "big.bin"), int64(SandboxMaxBytes))
	if full, err := IsFull(ctx, s, data, "r1"); err != nil || !full {
		t.Fatalf("old place is full: %v %v", full, err)
	}
	moved := t.TempDir()
	raw, err := sql.Open("sqlite", "file:"+shadow)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("UPDATE shared_bots SET workspace = ? WHERE bot_id = 'r1'", moved); err != nil {
		t.Fatal(err)
	}
	if full, err := IsFull(ctx, s, data, "r1"); err != nil || full {
		t.Fatalf("the new, empty place is measured, not the old full value: %v %v", full, err)
	}
}

func TestSweepAnnouncesANewlyFullBotOnce(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	ws := t.TempDir()
	s, _ := testdb.ShadowStore(t, budgetSeed(ws))
	clearCached("r1")
	t.Cleanup(func() { clearCached("r1") })
	mustFile(t, filepath.Join(ws, "big.bin"), int64(SandboxMaxBytes))
	first, err := Sweep(ctx, s, data)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].BotID != "r1" || !first[0].Measured.Full() {
		t.Fatalf("first sweep announces r1: %+v", first)
	}
	second, err := Sweep(ctx, s, data)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 {
		t.Fatalf("the same full episode is announced only once: %+v", second)
	}
}

func TestAnUnmeasurableLocalWorkspaceFailsClosed(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	s, _ := testdb.ShadowStore(t, budgetSeed(t.TempDir()))
	clearCached("r1")
	t.Cleanup(func() { clearCached("r1") })
	mustMkdir(t, filepath.Join(data, "outbox"))
	mustSymlink(t, t.TempDir(), filepath.Join(data, "outbox", "r1"))
	if full, err := IsFull(ctx, s, data, "r1"); !errors.Is(err, ErrUnavailable) || full {
		t.Fatalf("a local measurement that fails must not count as not full: %v %v", full, err)
	}
	if _, _, ok := Cached("r1"); ok {
		t.Fatal("a failed measurement is not cached")
	}
}

func TestAMissingLocalWorkspaceIsZeroNotAFailure(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	s, _ := testdb.ShadowStore(t, budgetSeed(filepath.Join(t.TempDir(), "not-yet")))
	clearCached("r1")
	t.Cleanup(func() { clearCached("r1") })
	if full, err := IsFull(ctx, s, data, "r1"); err != nil || full {
		t.Fatalf("a workspace that does not exist yet is an empty sandbox: %v %v", full, err)
	}
}
