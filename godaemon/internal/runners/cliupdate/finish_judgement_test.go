package cliupdate

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestClaudeInstallRejectsAVersionAboveTheExactConfirmedTarget(t *testing.T) {
	e := newCliEnv(t)
	e.seedRunning(t, "u-cl-hi", "local", "claude", "2.1.284", boot())
	fake := newFakeRunner([]string{"2.1.281", "2.1.285"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-cl-hi", "2.1.284", "claude", ptr(e.fence(t, "local")))
	if v["ok"] != false || v["reason"] != "target_not_reached" || v["to"] != "2.1.285" {
		t.Fatalf("result = %v, want target_not_reached at 2.1.285 for the exact 2.1.284 target", v)
	}
	if _, _, _, restarts := fake.counts(); restarts != 0 {
		t.Fatalf("restarts = %d, want 0", restarts)
	}
}

func TestClaudeInstallUsesOnePinnedTargetAndWaitsForASeparateRestartConfirmation(t *testing.T) {
	e := newCliEnv(t)
	e.seedRunning(t, "u-cl", "local", "claude", "2.1.284", boot())
	fake := newFakeRunner([]string{"2.1.281", "2.1.284"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-cl", "2.1.284", "claude", ptr(e.fence(t, "local")))
	if v["ok"] != true || v["to"] != "2.1.284" || v["restart_required"] != true || v["restart_status"] != "manual" {
		t.Fatalf("result = %v, want ok at 2.1.284 with a manual restart still required", v)
	}
	if installs, _, _, restarts := fake.counts(); installs != 1 || restarts != 0 {
		t.Fatalf("installs = %d restarts = %d, want exactly one install and no automatic restart", installs, restarts)
	}
	log, err := os.ReadFile(filepath.Join(e.dataDir, LogFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "目標 2.1.284") {
		t.Fatalf("the install must be pinned to the confirmed target in the log: %s", log)
	}
}

func TestAMarkInstalledLostCompareAndSwapIsNotDoneWhileTheNoticeIsStillOwed(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.ddl(t, "CREATE TRIGGER skip_notice_write BEFORE UPDATE OF update_notice ON runs BEGIN SELECT RAISE(IGNORE); END")
	_, current, err := e.svc.markInstalled(context.Background(), "local", "codex", "0.155.1", "0.157.0", e.fence(t, "local"))
	e.ddl(t, "DROP TRIGGER skip_notice_write")
	if err == nil {
		t.Fatalf("a lost compare-and-swap with the notice still owed must fail, not report success (current=%v)", current)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("the owed notice moved: %v", n)
	}
}

func TestARepointAfterTheNoticeFenceCheckDoesNotCommitTheOldAuthoritysNotice(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	fence := e.fence(t, "local")
	e.hosts.beforeRun = func() { e.hosts.set("local", "repointed") }
	count, current, err := e.svc.markInstalled(context.Background(), "local", "codex", "0.155.1", "0.157.0", fence)
	if err != nil || current || count != 0 {
		t.Fatalf("a repoint after the check must stop the old authority: count=%d current=%v err=%v", count, current, err)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("the old authority committed the notice: %v", n)
	}
}

func TestAStartedUpdatePersistsItsHostTargetForRecovery(t *testing.T) {
	e := newCliEnv(t)
	ctx := context.Background()
	e.hosts.set("cx-r", "target-a")
	e.exec(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-r','/x','r','cx-r',?)", db.Now())
	botID, _ := e.codexBotWithNotice(t, "cx-r", pendingCodex("0.155.1", "0.157.0"))
	e.exec(t, "UPDATE bots SET project_id = 'p-r' WHERE id = ?", botID)
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.157.0"}, nil)
	fake.installGate = make(chan struct{})
	fake.installHit = make(chan struct{}, 1)
	release := sync.OnceFunc(func() { close(fake.installGate) })
	t.Cleanup(release)
	started, err := e.svc.Start(ctx, http.Header{}, "cx-r", strptr("codex"), strptr("0.157.0"), fake)
	if err != nil || started["started"] != true {
		t.Fatalf("the remote install must start: %v %v", started, err)
	}
	select {
	case <-fake.installHit:
	case <-time.After(15 * time.Second):
		t.Fatal("the remote install never reached the installer")
	}
	id := started["update_id"].(string)
	var stored string
	if err := e.conn.QueryRow("SELECT host_target FROM cli_updates WHERE id = ?", id).Scan(&stored); err != nil || !strings.HasPrefix(stored, "target-a:") {
		t.Fatalf("the row must keep the host target it started on: %q %v", stored, err)
	}

	e.exec(t, "UPDATE cli_updates SET boot = 'dead-daemon' WHERE id = ?", id)
	out := e.svc.recoverRow(ctx, fake, e.scanRow(t, id), time.Millisecond, 5*time.Second)
	if out["ok"] != true || out["recovered"] != true {
		t.Fatalf("the same host on the same target must take over the orphan: %v", out)
	}
}
