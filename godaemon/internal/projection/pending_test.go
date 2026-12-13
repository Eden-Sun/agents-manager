package projection

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func failedUndo(t *testing.T) (*env, *config.Store, io.Closer) {
	t.Helper()
	e, store := seeded(t, "b1")
	old := rollbackTimeout
	rollbackTimeout = 100 * time.Millisecond
	t.Cleanup(func() { rollbackTimeout = old })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	locked := &lockedRollbackStore{Store: store, cancel: cancel, ready: make(chan struct{})}
	err := e.svc(locked).UpdateAndProject(ctx, func(c *config.Config) error {
		c.Projects[0].Label = "changed"
		return nil
	})
	if locked.lock == nil {
		t.Fatalf("the lock was not acquired: %v", err)
	}
	wantErr(t, Err(err), "還原也失敗", "下次寫設定或重啟 daemon 時會先把它退回")
	if got := mustGet(t, e.load()).Projects[0].Label; got != "changed" {
		t.Fatalf("config after failed undo: %q", got)
	}
	if got := e.liveProjects()[0].Label; got != "demo" {
		t.Fatalf("database after failed undo: %q", got)
	}
	if got := flat(e.rows("SELECT status FROM intents WHERE kind = 'config_write'")); got != "pending" {
		t.Fatalf("the failed write must stay recorded: %q", got)
	}
	return e, store, locked.lock
}

func pendingRows(e *env) string {
	return flat(e.rows("SELECT status, payload_json FROM intents WHERE kind = 'config_write' ORDER BY created_at"))
}

func TestARestartRollsBackAWriteThatWasReportedAsFailed(t *testing.T) {
	e, _, lock := failedUndo(t)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.project(e.load()); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, e.load()).Projects[0].Label; got != "demo" {
		t.Fatalf("config after restart: %q", got)
	}
	if got := e.liveProjects()[0].Label; got != "demo" {
		t.Fatalf("a restart must not project a change that was reported as failed: %q", got)
	}
	if got := pendingRows(e); got != "abandoned|{}" {
		t.Fatalf("intent %q", got)
	}
}

func TestTheNextWriteRollsBackTheFailedOneFirst(t *testing.T) {
	e, store, lock := failedUndo(t)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
		id := "b2"
		c.Projects[0].Bots = append(c.Projects[0].Bots, config.BotCfg{ID: &id, Name: "b2", Kind: "claude"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := mustGet(t, e.load())
	if cfg.Projects[0].Label != "demo" || len(cfg.Projects[0].Bots) != 2 {
		t.Fatalf("config %+v", cfg.Projects[0])
	}
	if got := e.liveProjects()[0].Label; got != "demo" || e.liveBotIDs() != "b1,b2" {
		t.Fatalf("database %q %q", got, e.liveBotIDs())
	}
	if got := pendingRows(e); got != "abandoned|{}" {
		t.Fatalf("intents %q", got)
	}
}

func TestAWriteWaitsWhileTheFailedOneStillCannotBeRolledBack(t *testing.T) {
	e, store, lock := failedUndo(t)
	defer lock.Close()
	err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
		c.Projects[0].Label = "later"
		return nil
	})
	var pending *PendingRollback
	if !errors.As(err, &pending) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error %v", err)
	}
	if got := mustGet(t, e.load()).Projects[0].Label; got != "changed" {
		t.Fatalf("config %q", got)
	}
	if got := e.liveProjects()[0].Label; got != "demo" {
		t.Fatalf("database %q", got)
	}
	if got := flat(e.rows("SELECT status FROM intents WHERE kind = 'config_write'")); got != "pending" {
		t.Fatalf("intent %q", got)
	}
	if err := e.project(store); err == nil {
		t.Fatal("a restart must not project config.toml while the failed write is still on it")
	}
	if got := e.liveProjects()[0].Label; got != "demo" {
		t.Fatalf("database after a blocked restart %q", got)
	}
}

func TestARollbackThatCollidesWithAHandEditIsReportedAndLetGo(t *testing.T) {
	e, _, lock := failedUndo(t)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	text := e.text()
	edited := strings.Replace(text, `"changed"`, `"by hand"`, 1)
	if edited == text {
		t.Fatalf("no label to edit in:\n%s", text)
	}
	e.write(edited)
	if err := e.project(e.load()); err != nil {
		t.Fatal(err)
	}
	if got := e.liveProjects()[0].Label; got != "by hand" {
		t.Fatalf("the hand edit is what config.toml holds now: %q", got)
	}
	if got := flat(e.rows("SELECT status, payload_json FROM intents WHERE kind = 'config_write'")); got != "failed|{}" {
		t.Fatalf("intent %q", got)
	}
	if len(e.owned.alerts) != 1 || e.owned.alerts[0].reason != "config_write_rollback_failed" {
		t.Fatalf("alerts %+v", e.owned.alerts)
	}
}

func TestAProjectedWriteDropsItsRecordInTheSameTransaction(t *testing.T) {
	e, store := seeded(t, "b1")
	if err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
		c.Projects[0].Label = "changed"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := pendingRows(e); got != "" {
		t.Fatalf("a projected write leaves no record behind: %q", got)
	}
	if err := e.svc(store).UpdateAndProject(bg, func(*config.Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := pendingRows(e); got != "" {
		t.Fatalf("a write that changes nothing records nothing: %q", got)
	}
}

func TestAWriteThatCannotBeRecordedIsUndone(t *testing.T) {
	e, store := seeded(t, "b1")
	e.ddl("CREATE TRIGGER no_record BEFORE INSERT ON intents BEGIN SELECT RAISE(ABORT, 'intents are read-only'); END")
	err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
		c.Projects[0].Label = "changed"
		return nil
	})
	wantErr(t, Err(err), "intents are read-only")
	if got := mustGet(t, e.load()).Projects[0].Label; got != "demo" {
		t.Fatalf("config %q", got)
	}
	if got := e.liveProjects()[0].Label; got != "demo" {
		t.Fatalf("database %q", got)
	}
}
