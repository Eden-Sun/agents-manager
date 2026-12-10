package start

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) activeRunID(bot ports.BotID) string {
	e.t.Helper()
	run, err := activeRun(context.Background(), e.svc, bot)
	if err != nil || run == nil {
		e.t.Fatal(err, run)
	}
	return run.ID
}

func TestRecheckRecoveryRejectsAnAlreadyReplacedRunBeforeStop(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	bot, diagnosed := e.botWithRun("user", "claude", "idle")
	e.exec("UPDATE runs SET state='exited', ended_at=? WHERE id=?", db.Now(), diagnosed)
	replacement := db.NewULID()
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at) VALUES (?,?,'running','idle','replacement-session',?)", replacement, bot.ID, db.Now())
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{ExpectedRestartRun: &diagnosed}, nil)
	if r, _ := reasonBusy(t, err); r != "restart_run_changed" {
		t.Fatal(r)
	}
	if slices.Contains(e.sw.herdr.methods(), "pane.close") {
		t.Fatal(e.sw.herdr.methods())
	}
	if got := e.activeRunID(bot.ID); got != replacement {
		t.Fatal(got)
	}
}

func TestRecheckRecoveryRefusesAnUnresumableRunWithoutStoppingIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at, ended_at) VALUES (?,?,'exited','idle','older-session',?,?)",
		db.NewULID(), bot.ID, db.Now(), db.Now())
	before := len(e.sw.herdr.methods())
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{ExpectedRestartRun: &run}, nil)
	if lcKind(err) != ports.LcConflict || lcBody(err)["reason"] != "cannot_resume" {
		t.Fatal(err)
	}
	if len(e.sw.herdr.methods()) != before {
		t.Fatal(e.sw.herdr.methods())
	}
	if got := e.activeRunID(bot.ID); got != run {
		t.Fatal(got)
	}
}
