package cliupdate

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestASecondInstallOnTheSameHostIsA409UntilTheFirstFinishes(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.157.0"}, nil)
	fake.installGate = make(chan struct{})
	fake.installHit = make(chan struct{}, 1)
	release := sync.OnceFunc(func() { close(fake.installGate) })
	t.Cleanup(release)
	ctx := context.Background()
	first, err := e.svc.Start(ctx, http.Header{}, "local", strptr("codex"), strptr("0.157.0"), fake)
	if err != nil || first["started"] != true {
		t.Fatalf("the first install must start: %v %v", first, err)
	}
	select {
	case <-fake.installHit:
	case <-time.After(15 * time.Second):
		t.Fatal("the first install never reached the installer")
	}
	id := first["update_id"].(string)

	_, err = e.svc.Start(ctx, http.Header{}, "local", strptr("codex"), strptr("0.157.0"), fake)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "cli_update_in_progress" || lc.Body["update_id"] != id || lc.Body["recovered"] != false {
		t.Fatalf("a second install on the same host must be a 409 naming the first: %v", err)
	}
	if installs, _, _, _ := fake.counts(); installs != 1 {
		t.Fatalf("the refused install reached the installer: installs = %d", installs)
	}

	release()
	waitFor(t, "the first install to finish and release the host", e.events.notify, func() bool {
		return len(e.events.done()) >= 1 && len(e.svc.RunningList(ctx)) == 0
	})
	if st, stored := e.rowStatus(t, id); st != "done" || stored["ok"] != true || stored["to"] != "0.157.0" {
		t.Fatalf("the first install's row = %s %v, want done ok to 0.157.0", st, stored)
	}

	e.exec(t, "UPDATE runs SET update_notice = ? WHERE id = ?", pending, run)
	again, err := e.svc.Start(ctx, http.Header{}, "local", strptr("codex"), strptr("0.157.0"), fake)
	if err != nil || again["started"] != true {
		t.Fatalf("once the first finished the host must take a new install: %v %v", again, err)
	}
	waitFor(t, "the second install to finish", e.events.notify, func() bool {
		return len(e.events.done()) >= 2 && len(e.svc.RunningList(ctx)) == 0
	})
}

func TestATargetThatDoesNotMatchThePendingNoticeIsRefused(t *testing.T) {
	e := newCliEnv(t)
	ctx := context.Background()
	fake := newFakeRunner([]string{"codex-cli 0.155.0", "codex-cli 0.157.0"}, nil)

	_, err := e.svc.Start(ctx, http.Header{}, "local", strptr("codex"), strptr("0.157.0"), fake)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "stale_target" || lc.Body["current_target"] != nil {
		t.Fatalf("with nothing pending the target must be refused as stale: %v", err)
	}

	e.codexBotWithNotice(t, "cx-a", pendingCodex("0.155.0", "0.156.1"))
	e.codexBotWithNotice(t, "cx-b", pendingCodex("0.155.0", "0.157.0"))
	if _, err := e.svc.Start(ctx, http.Header{}, "local", strptr("codex"), nil, fake); !errors.As(err, &lc) || lc.Kind != ports.LcBad {
		t.Fatalf("a missing target must be a bad request: %v", err)
	}
	_, err = e.svc.Start(ctx, http.Header{}, "local", strptr("codex"), strptr("0.156.1"), fake)
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "stale_target" || lc.Body["current_target"] != "0.157.0" {
		t.Fatalf("the older target must be refused and the current one named: %v", err)
	}
	if installs, _, _, _ := fake.counts(); installs != 0 {
		t.Fatalf("refused requests ran the installer %d times", installs)
	}

	ok, err := e.svc.Start(ctx, http.Header{}, "local", strptr("codex"), strptr("0.157.0"), fake)
	if err != nil || ok["target_version"] != "0.157.0" {
		t.Fatalf("the newest pending target must start: %v %v", ok, err)
	}
	waitFor(t, "the accepted install to finish", e.events.notify, func() bool {
		return len(e.events.done()) >= 1 && len(e.svc.RunningList(ctx)) == 0
	})
}

func TestClaudeInstallDoesNotDowngradeAHostThatOvertookTheSnapshotTarget(t *testing.T) {
	e := newCliEnv(t)
	e.seedRunning(t, "u-cl", "local", "claude", "2.1.284", boot())
	fake := newFakeRunner([]string{"2.1.285"}, nil)
	v := e.svc.run(context.Background(), fake, "local", "u-cl", "2.1.284", "claude", ptr(e.fence(t, "local")))
	if installs, _, _, _ := fake.counts(); installs != 0 {
		t.Fatalf("a host already past the snapshot target ran the installer %d times", installs)
	}
	if v["ok"] != true || v["already_installed"] != true || v["to"] != "2.1.285" {
		t.Fatalf("result = %v, want ok, already_installed, actual 2.1.285", v)
	}
}

func TestAChainedInstallWithdrawnForAHerdrUpgradeLeavesNoRows(t *testing.T) {
	e := newCliEnv(t)
	e.codexBotWithNotice(t, "cx", pendingCodex("0.155.1", "0.157.0"))
	e.svc.d.HerdrUpgrading = func(string) bool { return true }
	fake := newFakeRunner([]string{"codex-cli 0.155.1", "codex-cli 0.157.0"}, nil)
	_, err := e.svc.StartChained(context.Background(), http.Header{}, "local", strptr("codex"), strptr("0.157.0"), fake, strptr("chain-1"))
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("the install must be refused while herdr upgrades: %v", err)
	}
	var updates, members int
	if err := e.conn.QueryRow("SELECT (SELECT count(*) FROM cli_updates), (SELECT count(*) FROM cli_update_chain_members)").Scan(&updates, &members); err != nil {
		t.Fatal(err)
	}
	if updates != 0 || members != 0 {
		t.Fatalf("a withdrawn install keeps neither row: updates=%d members=%d", updates, members)
	}
}

func TestSweepRetriesOnlyWithdrawnUpdates(t *testing.T) {
	e := newCliEnv(t)
	ctx := context.Background()
	e.codexBotWithNotice(t, "cx", pendingCodex("0.155.1", "0.157.0"))
	e.svc.d.HerdrUpgrading = func(string) bool { return true }
	e.ddl(t, "CREATE TRIGGER refuse_delete BEFORE DELETE ON cli_updates BEGIN SELECT RAISE(ABORT,'busy'); END")
	fake := newFakeRunner(nil, nil)
	if _, err := e.svc.StartChained(ctx, nil, "local", strptr("codex"), strptr("0.157.0"), fake, strptr("chain")); err == nil {
		t.Fatal("expected rejection")
	}
	e.seedRunning(t, "active", "other", "claude", "2.1.284", boot())
	check := func(updates, members int) {
		var u, m, a int
		if err := e.conn.QueryRow("SELECT count(*),(SELECT count(*) FROM cli_update_chain_members),count(*) FILTER (WHERE id='active' AND status='running') FROM cli_updates").Scan(&u, &m, &a); err != nil || u != updates || m != members || a != 1 {
			t.Fatalf("updates=%d members=%d active=%d err=%v", u, m, a, err)
		}
	}
	check(2, 1)
	if e.svc.sweepRecoveries(ctx, fake) {
		t.Fatal("failed withdrawal needs another sweep")
	}
	e.ddl(t, "DROP TRIGGER refuse_delete")
	if !e.svc.sweepRecoveries(ctx, fake) {
		t.Fatal("retry failed")
	}
	check(1, 0)
}
