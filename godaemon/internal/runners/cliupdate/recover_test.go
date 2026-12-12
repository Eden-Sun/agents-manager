package cliupdate

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const deadBoot = "dead-daemon"

func (e *cliEnv) seedOrphan(t *testing.T, id, host, kind, target string, hostTarget *string) {
	t.Helper()
	now := db.Now()
	e.exec(t, "INSERT INTO cli_updates (id, host, kind, target_version, status, phase, boot, started_at, updated_at, host_target) VALUES (?, ?, ?, ?, 'running', 'installing', ?, ?, ?, ?)",
		id, host, kind, target, deadBoot, now, now, hostTarget)
}

func (e *cliEnv) scanRow(t *testing.T, id string) recoveryRow {
	t.Helper()
	rows, err := e.svc.unfinishedUpdates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.id == id {
			return r
		}
	}
	t.Fatalf("orphan %s was not enumerated: %v", id, rows)
	return recoveryRow{}
}

func localTarget() *string { return strptr("local") }

func TestADaemonRestartMidInstallLaunchesNoSecondInstallerAndReconciles(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedOrphan(t, "u-orphan", "local", "codex", "0.157.0", localTarget())
	e.up.behind["codex\x00local"] = "0.157.0"

	fake := newFakeRunner([]string{"codex-cli 0.157.0", "codex-cli 0.157.0"}, nil)
	_, startErr := e.svc.Start(context.Background(), http.Header{}, "local", strptr("codex"), strptr("0.157.0"), fake)
	lc, ok := startErr.(*ports.LcError)
	if !ok {
		t.Fatalf("start during the orphan: got %v, want a 409 conflict", startErr)
	}
	if lc.HTTPStatus() != http.StatusConflict {
		t.Fatalf("start during the orphan: got status %d (%v), want 409", lc.HTTPStatus(), lc.Body)
	}
	body := lc.Body
	if body["update_id"] != "u-orphan" || body["recovered"] != true || body["reason"] != "cli_update_in_progress" {
		t.Fatalf("conflict body = %v", body)
	}
	fake.busy = []bool{true, true}
	if installs, _, reads, _ := fake.counts(); installs != 0 || reads != 0 {
		t.Fatalf("the refused start ran %d installs and %d version reads", installs, reads)
	}
	listed := false
	for _, r := range e.svc.RunningList(context.Background()) {
		if r["update_id"] == "u-orphan" && r["recovered"] == true {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("the orphan is not listed as recovered: %v", e.svc.RunningList(context.Background()))
	}

	row := e.scanRow(t, "u-orphan")
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["ok"] != true || out["recovered"] != true || out["to"] != "0.157.0" {
		t.Fatalf("recovery result = %v", out)
	}
	_, probesA, readsA, _ := fake.counts()
	if probesA != 3 || readsA != 1 {
		t.Fatalf("probes/version reads = %d/%d, want 3/1 (busy, busy, free, then one version read)", probesA, readsA)
	}
	if installs, _, _, restarts := fake.counts(); installs != 0 || restarts != 0 {
		t.Fatalf("recovery installed %d times and restarted %d batches", installs, restarts)
	}
	if n := e.noticeOf(t, run); n == nil || !strings.Contains(*n, "已安裝") {
		t.Fatalf("the crashed install that reached the target must flip the notice: %v", n)
	}
	if st, _ := e.rowStatus(t, "u-orphan"); st != "done" {
		t.Fatalf("orphan row = %s, want done", st)
	}
	if len(e.events.done()) != 1 {
		t.Fatalf("done events = %v, want exactly one", e.events.done())
	}
	for _, r := range e.svc.RunningList(context.Background()) {
		if r["update_id"] == "u-orphan" {
			t.Fatal("the orphan still holds the host slot")
		}
	}

	e.up.behind["codex\x00local"] = "0.158.0"
	fake.versions = append(fake.versions, "codex-cli 0.158.0")
	accepted, startErr := e.svc.Start(context.Background(), http.Header{}, "local", strptr("codex"), strptr("0.158.0"), fake)
	if startErr != nil || accepted["started"] != true {
		t.Fatalf("the next update after recovery: got %v %v", accepted, startErr)
	}
	waitFor(t, "the claimed slot to be released", e.events.notify, func() bool {
		for _, r := range e.svc.RunningList(context.Background()) {
			if r["update_id"] == "u-orphan" {
				return false
			}
		}
		return len(e.events.done()) >= 2
	})
	if installs, _, _, _ := fake.counts(); installs != 1 {
		t.Fatalf("the next update installed %d times, want exactly one", installs)
	}
}

func TestRecoveryDoesNotAdoptARepointedHost(t *testing.T) {
	e := newCliEnv(t)
	host := "cx-rec"
	e.hosts.set(host, "target-a")
	pending := pendingCodex("0.155.1", "0.157.0")
	botID, run := e.codexBotWithNotice(t, "cx-r", pending)
	e.exec(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('prec','/x','b',?,?)", host, db.Now())
	e.exec(t, "UPDATE bots SET project_id = 'prec' WHERE id = ?", botID)
	e.seedOrphan(t, "u-repoint", host, "codex", "0.157.0", strptr("target-a:0/agents-manager"))
	row := e.scanRow(t, "u-repoint")
	e.hosts.set(host, "target-b")

	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["reason"] != "host_changed" || out["recovered"] != true {
		t.Fatalf("repointed recovery = %v, want host_changed", out)
	}
	if probes, _, reads, installs := func() (int, int, int, int) { i, p, v, _ := fake.counts(); return p, v, i, 0 }(); probes != 0 || reads != 0 || installs != 0 {
		t.Fatalf("repointed recovery probed %d times and read %d versions", probes, reads)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("the new target's notice moved: %v", n)
	}
	if st, _ := e.rowStatus(t, "u-repoint"); st != "failed" {
		t.Fatalf("row = %s, want failed", st)
	}
}

func TestRecoveryFailsClosedWhenALegacyRowHasNoDurableHostTarget(t *testing.T) {
	e := newCliEnv(t)
	e.seedOrphan(t, "u-legacy", "local", "codex", "0.157.0", nil)
	row := e.scanRow(t, "u-legacy")
	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["reason"] != "host_changed" {
		t.Fatalf("legacy recovery = %v, want host_changed", out)
	}
	if _, probes, reads, _ := fake.counts(); probes != 0 || reads != 0 {
		t.Fatalf("legacy recovery probed %d times, read %d versions", probes, reads)
	}
	if st, _ := e.rowStatus(t, "u-legacy"); st != "failed" {
		t.Fatalf("row = %s, want failed", st)
	}
}

func TestRecoveryRejectsAnUnsupportedDurableKindBeforeAnyHostProbe(t *testing.T) {
	e := newCliEnv(t)
	e.seedOrphan(t, "u-weird", "local", "unknown", "0.157.0", localTarget())
	row := e.scanRow(t, "u-weird")
	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["reason"] != "internal_error" || out["ok"] != false {
		t.Fatalf("unsupported kind recovery = %v", out)
	}
	if installs, probes, reads, _ := fake.counts(); probes != 0 || reads != 0 || installs != 0 {
		t.Fatalf("unsupported kind probed %d, read %d, installed %d", probes, reads, installs)
	}
	if st, _ := e.rowStatus(t, "u-weird"); st != "failed" {
		t.Fatalf("row = %s, want failed", st)
	}
}

func TestRecoveryRejectsAKindChangedAfterTheStartupScan(t *testing.T) {
	e := newCliEnv(t)
	e.seedOrphan(t, "u-kindswap", "local", "codex", "2.1.284", localTarget())
	row := e.scanRow(t, "u-kindswap")
	row.kind = "claude"
	fake := newFakeRunner([]string{"2.1.284"}, nil)
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["reason"] != "internal_error" || !strings.Contains(fmt.Sprint(out["error"]), "kind") {
		t.Fatalf("kind-swap recovery = %v, want internal_error naming the kind", out)
	}
	if _, probes, reads, _ := fake.counts(); probes != 0 || reads != 0 {
		t.Fatalf("kind-swap recovery probed %d times, read %d versions", probes, reads)
	}
}

func TestRecoveryDoesNotProbeARowRemovedAfterTheStartupScan(t *testing.T) {
	e := newCliEnv(t)
	e.seedOrphan(t, "u-removed", "local", "codex", "0.157.0", localTarget())
	row := e.scanRow(t, "u-removed")
	e.exec(t, "DELETE FROM cli_updates WHERE id = 'u-removed'")
	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["reason"] != "superseded" {
		t.Fatalf("removed-row recovery = %v, want superseded", out)
	}
	if _, probes, reads, _ := fake.counts(); probes != 0 || reads != 0 {
		t.Fatalf("removed-row recovery probed %d times, read %d versions", probes, reads)
	}
}

func TestClaudeRecoveryRequiresTheExactTargetAndNeverRestarts(t *testing.T) {
	e := newCliEnv(t)
	pending := upstreamupdate.ClaudePendingText(strptr("2.1.281"), "2.1.284")
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-cl','p1','cl','claude','tok',?)", db.Now())
	e.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, started_at, update_notice) VALUES ('run-cl','bot-cl','running','working',?,?)", db.Now(), pending)
	e.seedOrphan(t, "u-claude-rec", "local", "claude", "2.1.284", localTarget())
	row := e.scanRow(t, "u-claude-rec")
	fake := newFakeRunner([]string{"claude 2.1.285"}, nil)
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["ok"] != false || out["reason"] != "interrupted" {
		t.Fatalf("past-target claude recovery = %v, want interrupted (exact target only)", out)
	}
	if _, _, _, restarts := fake.counts(); restarts != 0 {
		t.Fatalf("claude recovery restarted %d batches", restarts)
	}
	if n := e.noticeOf(t, "run-cl"); n == nil || *n != pending {
		t.Fatalf("claude notice moved: %v", n)
	}
}

func TestACrashAfterTheInstallSucceededIsRecognisedWithoutReinstalling(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedOrphan(t, "u-crash-ok", "local", "codex", "0.157.0", localTarget())
	row := e.scanRow(t, "u-crash-ok")
	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["ok"] != true || out["to"] != "0.157.0" || out["recovered"] != true {
		t.Fatalf("recovery = %v", out)
	}
	if installs, _, _, restarts := fake.counts(); installs != 0 || restarts != 0 {
		t.Fatalf("recovery installed %d times, restarted %d batches", installs, restarts)
	}
	if n := e.noticeOf(t, run); n == nil || !strings.Contains(*n, "已安裝") {
		t.Fatalf("notice = %v, want flipped to installed", n)
	}
	if st, _ := e.rowStatus(t, "u-crash-ok"); st != "done" {
		t.Fatalf("row = %s, want done", st)
	}
}

func TestAnOrphanThatDidNotReachTheTargetOrNeverReleasedIsInterrupted(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedOrphan(t, "u-short", "local", "codex", "0.157.0", localTarget())
	row := e.scanRow(t, "u-short")
	fake := newFakeRunner([]string{"codex-cli 0.155.1"}, nil)
	out := e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second)
	if out["ok"] != false || out["reason"] != "interrupted" || out["to"] != "0.155.1" {
		t.Fatalf("short orphan recovery = %v, want interrupted at 0.155.1", out)
	}
	if installs, _, _, restarts := fake.counts(); installs != 0 || restarts != 0 {
		t.Fatalf("interrupted recovery installed %d, restarted %d", installs, restarts)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice moved: %v", n)
	}
	if st, _ := e.rowStatus(t, "u-short"); st != "failed" {
		t.Fatalf("row = %s, want failed", st)
	}

	e.seedOrphan(t, "u-stuck", "local", "codex", "0.157.0", localTarget())
	row = e.scanRow(t, "u-stuck")
	busyFake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	busyFake.busy = make([]bool, 1000)
	for i := range busyFake.busy {
		busyFake.busy[i] = true
	}
	out = e.svc.recoverRow(context.Background(), busyFake, row, time.Millisecond, 30*time.Millisecond)
	if out["reason"] != "interrupted" || !strings.Contains(fmt.Sprint(out["error"]), "還沒結束") {
		t.Fatalf("stuck orphan recovery = %v, want interrupted (never released)", out)
	}
	if installs, _, reads, restarts := busyFake.counts(); installs != 0 || reads != 0 || restarts != 0 {
		t.Fatalf("stuck orphan installed %d, read %d, restarted %d", installs, reads, restarts)
	}
	for _, r := range e.svc.RunningList(context.Background()) {
		if r["update_id"] == "u-stuck" {
			t.Fatal("the stuck orphan still holds the host slot")
		}
	}
}

func TestRecoveryKeepsTheFreeLockFenceThroughVersionAndNoticePublish(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedOrphan(t, "u-fence", "local", "codex", "0.157.0", localTarget())
	row := e.scanRow(t, "u-fence")

	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	fake.probeGate = make(chan struct{})
	fake.probeHit = make(chan struct{}, 1)
	out := make(chan map[string]any, 1)
	go func() { out <- e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second) }()
	<-fake.probeHit
	e.hosts.set("local", "moved")
	close(fake.probeGate)
	v := <-out
	if v["reason"] != "superseded" {
		t.Fatalf("recovery after the fence moved = %v, want superseded", v)
	}
	if _, _, reads, _ := fake.counts(); reads != 0 {
		t.Fatalf("recovery read %d versions after its fence moved", reads)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice moved: %v", n)
	}
}

func TestAStaleRecoveryEnumerationCannotSpawnAfterItsWorkerFinishes(t *testing.T) {
	e := newCliEnv(t)
	e.codexBotWithNotice(t, "cx", pendingCodex("0.155.1", "0.157.0"))
	e.seedOrphan(t, "u-stale", "local", "codex", "0.157.0", localTarget())
	row := e.scanRow(t, "u-stale")

	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	fake.probeGate = make(chan struct{})
	fake.probeHit = make(chan struct{}, 1)
	if !e.svc.spawnRecoveryWorker(fake, row) {
		t.Fatal("the first recovery worker was not spawned")
	}
	<-fake.probeHit
	stale := row
	close(fake.probeGate)
	waitFor(t, "the recovery worker to finish", e.events.notify, func() bool { return len(e.events.done()) == 1 })
	if e.svc.spawnRecoveryWorker(fake, stale) {
		t.Fatal("a stale enumeration spawned a second recovery after the worker finished")
	}
	installs, probes, reads, _ := fake.counts()
	if probes != 1 || reads != 1 || installs != 0 {
		t.Fatalf("probes/reads/installs = %d/%d/%d, want 1/1/0", probes, reads, installs)
	}
	if len(e.events.done()) != 1 {
		t.Fatalf("done events = %v, want exactly one", e.events.done())
	}
}

func TestAFailedStartupEnumerationIsRetriedAfterTheDbRecovers(t *testing.T) {
	e := newCliEnv(t)
	e.codexBotWithNotice(t, "cx", pendingCodex("0.155.1", "0.157.0"))
	e.seedOrphan(t, "u-retry-enum", "local", "codex", "0.157.0", localTarget())
	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)

	e.ddl(t, "ALTER TABLE cli_updates RENAME TO cli_updates_hidden")
	e.svc.startRecoverySweeper(fake, 2*time.Millisecond, 8*time.Millisecond, 2*time.Millisecond)
	e.ddl(t, "ALTER TABLE cli_updates_hidden RENAME TO cli_updates")
	waitFor(t, "the orphan to settle after the DB recovers", e.events.notify, func() bool {
		var st string
		err := e.conn.QueryRow("SELECT status FROM cli_updates WHERE id = 'u-retry-enum'").Scan(&st)
		return err == nil && st == "done"
	})
	installs, probes, reads, _ := fake.counts()
	if probes != 1 || reads != 1 || installs != 0 {
		t.Fatalf("probes/reads/installs = %d/%d/%d, want 1/1/0", probes, reads, installs)
	}
	if len(e.events.done()) != 1 {
		t.Fatalf("done events = %v, want exactly one", e.events.done())
	}
	if e.slotHeld("u-retry-enum") {
		t.Fatal("the recovered orphan still holds the host slot")
	}
	e.seedRunning(t, "u-after-retry", "local", "codex", "0.157.0", boot())
}

func TestRecoveryKeepsItsDurableDebtUntilMarkInstalledSucceeds(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedOrphan(t, "u-debt", "local", "codex", "0.157.0", localTarget())
	row := e.scanRow(t, "u-debt")

	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	fake.probeGate = make(chan struct{})
	fake.probeHit = make(chan struct{}, 1)
	fake.versionHit = make(chan struct{}, 1)
	out := make(chan map[string]any, 1)
	go func() { out <- e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second) }()
	<-fake.probeHit
	lockConn, err := e.plain.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Close()
	if _, err := lockConn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err := lockConn.ExecContext(context.Background(), "UPDATE cli_updates SET updated_at = updated_at WHERE id = 'u-debt'"); err != nil {
		t.Fatal(err)
	}
	close(fake.probeGate)
	select {
	case <-fake.versionHit:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the version read that precedes the blocked notice write")
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice settled before its durable write landed: %v", n)
	}
	if st, _ := e.rowStatus(t, "u-debt"); st != "running" {
		t.Fatalf("row settled before the notice debt was paid: %s", st)
	}
	if len(e.events.done()) != 0 {
		t.Fatal("recovery published done while its notice write was still owed")
	}
	if _, err := lockConn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	v := <-out
	if v["ok"] != true || v["recovered"] != true {
		t.Fatalf("recovery = %v", v)
	}
	if installs, _, _, _ := fake.counts(); installs != 0 {
		t.Fatalf("recovery installed %d times while settling its debt", installs)
	}
	if n := e.noticeOf(t, run); n == nil || !strings.Contains(*n, "已安裝") {
		t.Fatalf("notice = %v, want flipped after the debt settled", n)
	}
	if st, _ := e.rowStatus(t, "u-debt"); st != "done" {
		t.Fatalf("row = %s, want done", st)
	}
}

func TestAFailedNoticeWriteStaysOwedAndSettlesOnlyAfterTheDatabaseRecovers(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedOrphan(t, "u-notice", "local", "codex", "0.157.0", localTarget())
	row := e.scanRow(t, "u-notice")
	e.logs = captureLogs(t)
	e.ddl(t, "CREATE TRIGGER fail_update_notice BEFORE UPDATE OF update_notice ON runs BEGIN SELECT RAISE(ABORT, 'transient notice update failure'); END")
	fake := newFakeRunner([]string{"codex-cli 0.157.0"}, nil)
	out := make(chan map[string]any, 1)
	go func() { out <- e.svc.recoverRow(context.Background(), fake, row, time.Millisecond, 5*time.Second) }()

	e.waitLog(t, "the failed notice write", "could not durably mark CLI update notices installed")
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("the failed write must leave the pending notice intact: %v", n)
	}
	if st, _ := e.rowStatus(t, "u-notice"); st != "running" {
		t.Fatalf("row settled while its notice write was owed: %s", st)
	}
	if len(e.events.done()) != 0 {
		t.Fatalf("done published while the notice write was owed: %v", e.events.done())
	}
	e.ddl(t, "DROP TRIGGER fail_update_notice")

	var v map[string]any
	select {
	case v = <-out:
	case <-time.After(15 * time.Second):
		t.Fatal("recovery did not resume after the notice write recovered")
	}
	if v["ok"] != true || v["recovered"] != true {
		t.Fatalf("recovery = %v", v)
	}
	if installs, _, _, _ := fake.counts(); installs != 0 {
		t.Fatalf("recovery installed %d times while settling its debt", installs)
	}
	if n := e.noticeOf(t, run); n == nil || !strings.Contains(*n, "已安裝") {
		t.Fatalf("notice = %v, want flipped once the write landed", n)
	}
	if st, _ := e.rowStatus(t, "u-notice"); st != "done" {
		t.Fatalf("row = %s, want done", st)
	}
	if len(e.events.done()) != 1 {
		t.Fatalf("done events = %v, want exactly one", e.events.done())
	}
}

func TestRecoveryEnumeratesOnlyRowsLeftByAnEarlierDaemon(t *testing.T) {
	e := newCliEnv(t)
	e.seedRunning(t, "u-own", "local", "codex", "0.157.0", boot())
	e.seedOrphan(t, "u-dead", "m4p", "codex", "0.157.0", strptr("m4p"))
	rows, err := e.svc.unfinishedUpdates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.id)
	}
	if !slices.Equal(ids, []string{"u-dead"}) {
		t.Fatalf("recovery enumerated %v, want only the row from the dead daemon", ids)
	}
}
