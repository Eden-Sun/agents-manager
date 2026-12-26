package stop

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var bg = context.Background()

type recordingTrash struct {
	Trash
	touched int
}

func (t *recordingTrash) HandedOffTo(context.Context, ports.BotID) (*string, error) {
	t.touched++
	return nil, nil
}

func TestInvalidIDsDoNotAccessOrRemoveLocalBotDirs(t *testing.T) {
	trash := &recordingTrash{}
	p := &Purger{Trash: trash}
	for _, id := range []string{"", "..", "../x", "a/b", strings.Repeat("a", 65)} {
		if p.PurgeBotDir(bg, id, "local") {
			t.Fatal(id)
		}
	}
	if trash.touched != 0 {
		t.Fatal("an invalid id must not reach the trash port")
	}
}

func TestAnOrdinaryStopRecordsStoppedAndClosesThePaneAndEmptyTab(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	done, err := e.s.StopBot(bg, "b")
	if err != nil || !done {
		t.Fatal(done, err)
	}
	if e.state() != "stopped" || e.status(turn) != "failed" || e.notes(turn) != "run stopped by user" {
		t.Fatal(e.state(), e.status(turn), e.notes(turn))
	}
	if e.h.count("agent.send_keys:ctrl+c") != 2 || e.h.count("pane.close") != 1 || e.h.count("tab.close:tab") != 1 {
		t.Fatal(e.h.calls)
	}
	if len(e.w.revoked) != 1 || len(e.w.previews) != 1 {
		t.Fatal(e.w.revoked, e.w.previews)
	}
	if done, err := e.s.StopBot(bg, "b"); done || err != nil {
		t.Fatal("no run left", done, err)
	}
}

func TestUnlocksEvenWhenTheKeysCannotBeSent(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	e.h.escErr = errors.New("timeout")
	out, err := e.s.AbortTurns(bg, "b", nil)
	if err != nil || out.KeysSent || out.KeyError == nil || len(out.Aborted) != 1 || e.status(turn) != "failed" {
		t.Fatal(out, err)
	}
}

func TestStopNeverClosesTheUsersPane(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET herdr_session='default' WHERE id='r'")
	e.hosts.SetConnected(ports.HostFence{HostID: "local", Generation: 1}, "default", true)
	if done, err := e.s.StopBot(bg, "b"); !done || err != nil {
		t.Fatal(done, err)
	}
	if e.h.count("pane.close") != 0 {
		t.Fatal("the user's pane stays open")
	}
}

func TestAQuarantinedAPIStopIsPreCASAndCLIStopStillWorks(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('ra','api','running','idle','t')")
	e.api.ready = false
	_, err := e.s.StopBot(bg, "api")
	if body := reason(t, err, ports.LcUnavailable); body["error"] != "api_startup_quarantined" {
		t.Fatal(body)
	}
	if e.str("SELECT state FROM runs WHERE id='ra'") != "running" {
		t.Fatal("refused before the CAS")
	}
	if done, err := e.s.StopBot(bg, "b"); !done || err != nil {
		t.Fatal(done, err)
	}
	e.api.ready = true
	if done, err := e.s.StopBot(bg, "api"); !done || err != nil || e.str("SELECT state FROM runs WHERE id='ra'") != "stopped" {
		t.Fatal(done, err)
	}
}

func TestSameRunStopTransactionFencesAndRollsBackShutdown(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('ra','api','running','idle','t')")
	key := APIRunKey{BotID: "api", RunID: "ra"}
	if _, err := e.s.APIBeginStopTransaction(bg, APIRunKey{BotID: "b", RunID: "r"}, APIBeginStopMode{}, nil); !errors.Is(err, APIIdentityMismatch) {
		t.Fatal(err)
	}
	down := make(chan struct{})
	e.s.race = func(point, _ string) {
		if point == "api_begin_stop_before_commit" {
			close(down)
		}
	}
	if _, err := e.s.APIBeginStopTransaction(bg, key, APIBeginStopMode{}, down); !errors.Is(err, APIBusy) {
		t.Fatal(err)
	}
	if e.str("SELECT state FROM runs WHERE id='ra'") != "running" {
		t.Fatal("rolled back")
	}
	if _, err := e.s.APIBeginStopTransaction(bg, key, APIBeginStopMode{}, down); !errors.Is(err, APIBusy) {
		t.Fatal(err)
	}
}

func TestSameRunStopWithdrawRollbackAndPair(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('ra','api','running','idle','t')")
	key := APIRunKey{BotID: "api", RunID: "ra"}
	e.w.withdrawErr = errors.New("injected")
	if _, err := e.s.APIBeginStopTransaction(bg, key, APIBeginStopMode{Withdraw: true}, nil); !errors.Is(err, APIStorage) {
		t.Fatal(err)
	}
	if e.str("SELECT state FROM runs WHERE id='ra'") != "running" {
		t.Fatal("stopping and the withdrawal stand or fall together")
	}
	e.w.withdrawErr = nil
	out, err := e.s.APIBeginStopTransaction(bg, key, APIBeginStopMode{Withdraw: true}, nil)
	if err != nil || !out.Applied || e.str("SELECT state FROM runs WHERE id='ra'") != "stopping" {
		t.Fatal(out, err)
	}
}

func TestSameRunStopShutdownAfterCommitIsAmbiguous(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('ra','api','running','idle','t')")
	down := make(chan struct{})
	e.s.race = func(point, _ string) {
		if point == "api_begin_stop_after_commit" {
			close(down)
		}
	}
	if _, err := e.s.APIBeginStopTransaction(bg, APIRunKey{BotID: "api", RunID: "ra"}, APIBeginStopMode{}, down); !errors.Is(err, APIUnconfirmed) {
		t.Fatal(err)
	}
}

func TestSameRunStopCommitErrorIsAmbiguous(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('ra','api','running','idle','t')")
	e.exec("CREATE TABLE fixture_parent(id INTEGER PRIMARY KEY)")
	e.exec("CREATE TABLE fixture_child(parent INTEGER REFERENCES fixture_parent(id) DEFERRABLE INITIALLY DEFERRED)")
	e.exec("CREATE TRIGGER fixture_commit_error AFTER UPDATE OF state ON runs WHEN NEW.id='ra' BEGIN INSERT INTO fixture_child(parent) VALUES(7); END")
	if _, err := e.s.APIBeginStopTransaction(bg, APIRunKey{BotID: "api", RunID: "ra"}, APIBeginStopMode{}, nil); !errors.Is(err, APIUnconfirmed) {
		t.Fatal(err)
	}
}

func TestAStopThatCannotRecordStoppingDoesNothingToTheAgent(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	e.refuseState("stopping")
	_, err := e.s.StopBot(bg, "b")
	reason(t, err, ports.LcUpstream)
	if e.state() != "running" || e.status(turn) != "in_flight" || e.h.total() != 0 {
		t.Fatal(e.state(), e.status(turn), e.h.calls)
	}
}

func TestAStopWhoseStoppedStateCannotBeRecordedIsNotReportedAsDone(t *testing.T) {
	e := newEnv(t)
	e.refuseState("stopped")
	done, err := e.s.StopBot(bg, "b")
	if body := reason(t, err, ports.LcUncommitted); done || body["error"] != "stop_state_uncommitted" {
		t.Fatal(done, body)
	}
	if e.state() != "stopping" || len(e.w.revoked) != 0 {
		t.Fatal("no teardown before the durable end state", e.state(), e.w.revoked)
	}
	e.acceptState("stopped")
	e.s.FinishStop(bg, "r")
	if e.state() != "stopped" || len(e.w.revoked) != 1 {
		t.Fatal(e.state(), e.w.revoked)
	}
}

func TestAFinishStopThatCannotReadTheHostRecordsNothingYet(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET state='stopping' WHERE id='r'")
	e.exec("ALTER TABLE projects RENAME TO projects_hidden")
	e.s.FinishStop(bg, "r")
	if e.state() != "stopping" || len(e.w.revoked) != 0 {
		t.Fatal("nothing recorded and no pane unwatched under a guessed host", e.state())
	}
	e.exec("ALTER TABLE projects_hidden RENAME TO projects")
	e.s.FinishStop(bg, "r")
	if e.state() != "stopped" {
		t.Fatal(e.state())
	}
}

func TestAFencedRestartDoesNotSendStopToARepointedHost(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	fence := ports.HostFence{HostID: "local", Generation: 1}
	e.s.race = func(point, _ string) {
		if point == "stop_before_stopping" {
			e.hosts.SetFence("local", ports.HostFence{HostID: "local", Generation: 2})
		}
	}
	e.locked(func(g ports.BotLockGuard) {
		_, err := e.s.StopForRestartLocked(bg, g, &fence)
		if body := reason(t, err, ports.LcConflict); body["reason"] != "host_superseded" {
			t.Fatal(body)
		}
	})
	if e.h.count("agent.send_keys:ctrl+c") != 0 || e.state() != "running" || e.status(turn) != "in_flight" {
		t.Fatal(e.h.calls, e.state())
	}
}

func TestAFencedRestartDoesNotCleanAPreviewOnARepointedHost(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET state='stopped' WHERE id='r'")
	stale := ports.HostFence{HostID: "local", Generation: 2}
	e.locked(func(g ports.BotLockGuard) {
		_, err := e.s.StopForRestartLocked(bg, g, &stale)
		if body := reason(t, err, ports.LcConflict); body["reason"] != "host_superseded" {
			t.Fatal(body)
		}
	})
}

func TestAForceAbortThatCannotReadTheInFlightTurnSendsNoEsc(t *testing.T) {
	e := newEnv(t)
	e.turn("t1", "in_flight")
	e.exec("ALTER TABLE turns RENAME TO turns_unreadable")
	if _, err := e.s.AbortTurns(bg, "b", nil); err == nil {
		t.Fatal("expected an error")
	}
	if e.h.count("agent.send_keys:esc") != 0 {
		t.Fatal(e.h.calls)
	}
}

func TestAForceAbortWhoseNoteCannotBeWrittenChangesNothing(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "failed")
	e.exec("UPDATE turns SET delivery='unknown' WHERE id=?", turn)
	e.exec("CREATE TRIGGER refuse_abort_note BEFORE INSERT ON messages WHEN NEW.turn_id = 't1' BEGIN SELECT RAISE(ABORT, 'injected'); END")
	if _, err := e.s.AbortTurns(bg, "b", nil); err == nil {
		t.Fatal("no aborted without the note")
	}
	if e.delivery(turn) != "unknown" || e.notes(turn) != "" {
		t.Fatal(e.delivery(turn), e.notes(turn))
	}
	e.exec("DROP TRIGGER refuse_abort_note")
	out, err := e.s.AbortTurns(bg, "b", nil)
	if err != nil || len(out.Aborted) != 1 || e.delivery(turn) != "failed" || e.notes(turn) == "" {
		t.Fatal(out, err)
	}
}

func TestADefaultSessionAgentThatIgnoresCtrlCIsNotRecordedAsStopped(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET herdr_session='default' WHERE id='r'")
	e.hosts.SetConnected(ports.HostFence{HostID: "local", Generation: 1}, "default", true)
	e.h.ignoreExit = true
	_, err := e.s.StopBot(bg, "b")
	if reason(t, err, ports.LcUpstream); !strings.Contains(err.Error(), "stop_not_confirmed") || e.state() != "running" || e.h.count("pane.close") != 0 {
		t.Fatal(err, e.state())
	}
}

func (e *env) paneExitsAt(point string) {
	e.s.race = func(p, _ string) {
		if p == point {
			e.exec("UPDATE runs SET state='exited', ended_at='t' WHERE id='r'")
		}
	}
}

func TestAStopThatFindsItsRunAlreadyEndedDoesNotTouchThePane(t *testing.T) {
	e := newEnv(t)
	e.paneExitsAt("stop_before_stopping")
	done, err := e.s.StopBot(bg, "b")
	if done || err != nil || e.h.total() != 0 {
		t.Fatal(done, err, e.h.calls)
	}
}

func TestAPaneExitThatLandsDuringAStopStillLeavesItRecordedAsAUserStop(t *testing.T) {
	e := newEnv(t)
	e.paneExitsAt("stop_before_stopped")
	if done, err := e.s.StopBot(bg, "b"); !done || err != nil || e.state() != "stopped" {
		t.Fatal(done, err, e.state())
	}
}

func TestAStopWhoseRelabelAfterAPaneExitCannotBeWrittenIsNotReportedAsDone(t *testing.T) {
	e := newEnv(t)
	e.paneExitsAt("stop_before_stopped")
	e.refuseState("stopped")
	done, err := e.s.StopBot(bg, "b")
	if reason(t, err, ports.LcUncommitted); done || e.state() != "exited" {
		t.Fatal(done, e.state())
	}
}

func TestARestartWhoseOldRunAPaneExitEndedKeepsItExited(t *testing.T) {
	e := newEnv(t)
	e.paneExitsAt("stop_before_stopped")
	e.locked(func(g ports.BotLockGuard) {
		if done, err := e.s.StopForRestartLocked(bg, g, nil); !done || err != nil {
			t.Fatal(done, err)
		}
	})
	if e.state() != "exited" {
		t.Fatal(e.state())
	}
}

func (e *env) waiting() string {
	id := e.turn("waiting", "queued")
	e.exec("UPDATE turns SET awaits_start=1 WHERE id=?", id)
	return id
}

func TestAStopWhoseWithdrawalCannotBeWrittenDoesNothingAtAll(t *testing.T) {
	e := newEnv(t)
	id := e.waiting()
	e.w.withdrawErr = errors.New("injected")
	_, err := e.s.StopBot(bg, "b")
	reason(t, err, ports.LcUpstream)
	if e.state() != "running" || e.status(id) != "queued" || e.h.total() != 0 {
		t.Fatal(e.state(), e.status(id))
	}
}

func TestAWithdrawalMadeWithStoppingSurvivesAnUnrecordedStopped(t *testing.T) {
	e := newEnv(t)
	id := e.waiting()
	e.refuseState("stopped")
	_, err := e.s.StopBot(bg, "b")
	reason(t, err, ports.LcUncommitted)
	if e.status(id) != "failed" || len(e.w.announced) != 1 {
		t.Fatal(e.status(id), e.w.announced)
	}
}

func TestARestartDoesNotWithdrawWhatWaitsForTheStart(t *testing.T) {
	e := newEnv(t)
	id := e.waiting()
	e.locked(func(g ports.BotLockGuard) {
		if _, err := e.s.StopForRestartLocked(bg, g, nil); err != nil {
			t.Fatal(err)
		}
	})
	if e.status(id) != "queued" {
		t.Fatal(e.status(id))
	}
}

func TestAUserStopThatRacedAPaneExitStillWithdrawsWhatWaitedForTheStart(t *testing.T) {
	e := newEnv(t)
	id := e.waiting()
	e.paneExitsAt("stop_before_stopped")
	if _, err := e.s.StopBot(bg, "b"); err != nil {
		t.Fatal(err)
	}
	if e.status(id) != "failed" {
		t.Fatal(e.status(id))
	}
}

func TestAStopWhoseInFlightTurnCannotBeClosedDoesNotTouchTheAgent(t *testing.T) {
	e := newEnv(t)
	turn := e.turn("t1", "in_flight")
	e.refuseTurnClose(turn)
	_, err := e.s.StopBot(bg, "b")
	if body := reason(t, err, ports.LcUnavailable); body["error"] != "turn_state_unwritable" || body["turn_id"] != turn {
		t.Fatal(body)
	}
	if e.state() != "running" || e.h.count("agent.send_keys:ctrl+c") != 0 {
		t.Fatal(e.state(), e.h.calls)
	}
}

func TestIdleStopRefusesWorkingQueuedAndBackgroundJobs(t *testing.T) {
	e := newEnv(t)
	refused := func(want string) {
		t.Helper()
		e.locked(func(g ports.BotLockGuard) {
			_, err := e.s.StopBotLockedIfIdle(bg, g)
			if body := reason(t, err, ports.LcConflict); body["reason"] != want {
				t.Fatal(body)
			}
		})
	}
	e.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	refused("no_longer_idle")
	e.exec("UPDATE runs SET agent_status='idle' WHERE id='r'")
	e.turn("q", "queued")
	refused("no_longer_idle")
	e.w.jobs = 2
	e.locked(func(g ports.BotLockGuard) {
		_, err := e.s.StopForRestartIfIdleLocked(bg, g, ports.JobsRule{Refuse: true}, nil)
		if body := reason(t, err, ports.LcConflict); body["busy"] != "background_jobs" {
			t.Fatal(body)
		}
		_, err = e.s.StopForRestartIfIdleLocked(bg, g, ports.JobsRule{Refuse: true, MustRead: true, Allowed: 1}, nil)
		if body := reason(t, err, ports.LcConflict); body["busy"] != "background_jobs" || body["background_jobs"] != uint32(2) {
			t.Fatal("one more job than the user agreed to stop", body)
		}
		e.w.jobsUnread = true
		_, err = e.s.StopForRestartIfIdleLocked(bg, g, ports.JobsRule{Refuse: true, MustRead: true, Allowed: 2}, nil)
		if body := reason(t, err, ports.LcConflict); body["busy"] != "background_jobs_unreadable" {
			t.Fatal(body)
		}
		e.w.jobsUnread = false
		if done, err := e.s.StopForRestartIfIdleLocked(bg, g, ports.JobsRule{Refuse: true, MustRead: true, Allowed: 2}, nil); !done || err != nil {
			t.Fatal("neither a queued prompt nor the two jobs the user agreed to stop block the restart", done, err)
		}
	})
}

func TestTheIdleNoticeConditionIsValidSQL(t *testing.T) {
	e := newEnv(t)
	idle := "2026-09-16T12:00:00.000Z"
	err := e.store.Write(bg, func(q dbConn) error {
		moved, err := AdmitIdleStop(bg, q, "r", "b", false, &idle)
		if moved {
			t.Error("no child_done_state row: nothing was notified")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMovingAPaneToItsOwnTabIsIdempotentForASoloPane(t *testing.T) {
	e := newEnv(t)
	e.h.tabs[0].PaneCount = 1
	if err := e.s.MovePaneToOwnTab(bg, "b"); err != nil || e.h.count("pane.move") != 0 {
		t.Fatal(err, e.h.calls)
	}
	e.h.tabs[0].PaneCount = 2
	if err := e.s.MovePaneToOwnTab(bg, "b"); err != nil || e.h.count("pane.move") != 1 || e.str("SELECT tab_id FROM runs WHERE id='r'") != "tab-new" {
		t.Fatal(err, e.h.calls)
	}
}

func TestAReusedPaneIsNeverDriven(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET native_session_id='ours' WHERE id='r'")
	e.h.agents["p1"] = ports.HerdrAgentInfo{Name: "someone", PaneID: "p1", AgentSession: &ports.HerdrAgentSession{Value: "theirs"}}
	_, err := e.s.StopBot(bg, "b")
	if body := reason(t, err, ports.LcConflict); body["reason"] != "pane_reused" || e.h.total() != 0 {
		t.Fatal(body, e.h.calls)
	}
}

func TestKeyFateTellsRefusedFromUnanswered(t *testing.T) {
	if keyFate(nil) != KeyApplied || keyFate(&herdr.HerdrError{}) != KeyNotApplied || keyFate(errors.New("timeout")) != KeyUnknown {
		t.Fatal("wrong key fate")
	}
}

func TestAFencedRestartAcceptsACapturedTicketOnTheSameAuthority(t *testing.T) {
	e := newEnv(t)
	fence := ports.HostFence{HostID: "local", Generation: 1, Ticket: 7}
	e.locked(func(g ports.BotLockGuard) {
		if _, err := e.s.StopForRestartLocked(bg, g, &fence); err != nil {
			t.Fatal(err)
		}
	})
	if e.h.count("agent.send_keys:ctrl+c") == 0 {
		t.Fatal("the ticket must not read as a repointed host", e.h.calls, e.state())
	}
}

func TestABotInPhoneModeIsNotPutToSleep(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status='idle' WHERE id='r'")
	e.s.d.OnPhone = func(ports.BotID) bool { return true }
	e.locked(func(g ports.BotLockGuard) {
		_, err := e.s.StopBotLockedIfIdle(bg, g)
		if body := reason(t, err, ports.LcConflict); body["busy"] != "phone_mode" {
			t.Fatal(body)
		}
	})
}
