package stop

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func busy(t *testing.T) (*env, string) {
	e := newEnv(t)
	e.exec("UPDATE runs SET agent_status='working' WHERE id='r'")
	return e, e.turn("t1", "in_flight")
}

func (e *env) loseTurnWrites() {
	e.exec("CREATE TRIGGER lost_turn_write BEFORE UPDATE OF status ON turns BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END")
}

func (e *env) healTurnWrites() { e.exec("DROP TRIGGER lost_turn_write") }

func (e *env) interrupt() error { return e.s.InterruptTurn(bg, "b", nil) }

func (e *env) escs() int { return e.h.count("agent.send_keys:esc") }

func (e *env) settleNow() error { return e.s.settleRetry(bg, "b") }

func (e *env) at(ms int) string {
	return iso(e.clock.Now().Add(time.Duration(ms) * time.Millisecond))
}

func promptLine(text, at string) string {
	return `{"type":"user","promptId":"p-run","timestamp":"` + at + `","message":{"role":"user","content":"` + text + `"}}`
}

func escMarker(at string) string {
	return `{"type":"user","promptId":"p-run","interruptedMessageId":"msg_1","timestamp":"` + at + `","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`
}

func endTurnLine(at string) string {
	return `{"type":"assistant","timestamp":"` + at + `","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}}`
}

func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestACodexInterruptKeepsTheStreamedPlanMarkedIncomplete(t *testing.T) {
	e, turn := busy(t)
	e.exec("UPDATE bots SET kind='codex' WHERE id='b'")
	e.w.partial, e.h.plain = "Proposed Plan", "screen"
	if err := e.s.CloseTurn(bg, "b", "r", turn, InterruptNote); err != nil {
		t.Fatal(err)
	}
	got := e.str("SELECT group_concat(role||':'||content||':'||incomplete||':'||source, '|') FROM (SELECT * FROM messages WHERE turn_id=? ORDER BY rowid)", turn)
	if got != "assistant:Proposed Plan:1:terminal_fallback|system:interrupted by user:0:system" {
		t.Fatal(got)
	}
}

func TestAnEscThatLandedWhileTheTurnCouldNotBeClosedIsNotAPlainSuccess(t *testing.T) {
	e, turn := busy(t)
	e.loseTurnWrites()
	body := reason(t, e.interrupt(), ports.LcUncommitted)
	if body["error"] != "interrupt_state_uncommitted" || body["turn_id"] != turn || body["esc_sent"] != true || e.escs() != 1 || e.status(turn) != "in_flight" {
		t.Fatal(body)
	}
}

func TestRetryingTheSameInterruptNeverPressesEscTwice(t *testing.T) {
	e, turn := busy(t)
	e.loseTurnWrites()
	reason(t, e.interrupt(), ports.LcUncommitted)
	reason(t, e.interrupt(), ports.LcUncommitted)
	e.healTurnWrites()
	if err := e.interrupt(); err != nil {
		t.Fatal(err)
	}
	if e.escs() != 1 || e.status(turn) != "failed" || e.notes(turn) != InterruptNote {
		t.Fatal(e.escs(), e.status(turn), e.notes(turn))
	}
}

func TestARetryBoundToTheOldTurnNeverEscapesTheNextOne(t *testing.T) {
	e, turn := busy(t)
	e.loseTurnWrites()
	reason(t, e.interrupt(), ports.LcUncommitted)
	e.healTurnWrites()
	if err := e.settleNow(); err != nil || e.status(turn) != "failed" {
		t.Fatal(err)
	}
	next := e.turn("t2", "in_flight")
	if err := e.settleNow(); err != nil {
		t.Fatal(err)
	}
	body := reason(t, e.s.InterruptTurn(bg, "b", &turn), ports.LcConflict)
	if body["reason"] != "turn_not_in_flight" || body["in_flight_turn_id"] != next || e.escs() != 1 || e.status(next) != "in_flight" {
		t.Fatal(body)
	}
}

func (e *env) afterArrival(fn func()) {
	e.s.race = func(point, _ string) {
		if point == "interrupt_after_arrival" {
			fn()
		}
	}
}

func TestAnInterruptAimedAtAFinishedTurnDoesNotHitTheQueuedPromptThatTookOver(t *testing.T) {
	e, turn := busy(t)
	e.afterArrival(func() {
		e.exec("UPDATE turns SET status='completed' WHERE id=?", turn)
		e.turn("next", "in_flight")
	})
	body := reason(t, e.interrupt(), ports.LcConflict)
	if body["turn_id"] != turn || body["in_flight_turn_id"] != "next" || body["esc_sent"] != false || e.escs() != 0 || e.status("next") != "in_flight" || len(e.s.pending("b")) != 0 {
		t.Fatal(body)
	}
}

func TestAnInterruptThatArrivedWhileAQueuedPromptWasBeingTypedDoesNotHitIt(t *testing.T) {
	e, turn := busy(t)
	e.exec("UPDATE turns SET delivery='pending', claimed_from_queue=1 WHERE id=?", turn)
	e.afterArrival(func() { e.exec("UPDATE turns SET delivery='ok' WHERE id=?", turn) })
	body := reason(t, e.interrupt(), ports.LcConflict)
	if body["turn_id"] != nil || body["in_flight_turn_id"] != turn || e.escs() != 0 || e.status(turn) != "in_flight" {
		t.Fatal(body)
	}
}

func TestADirectlySentTurnStillBeingTypedCanBeInterrupted(t *testing.T) {
	e, turn := busy(t)
	e.exec("UPDATE turns SET delivery='pending' WHERE id=?", turn)
	e.afterArrival(func() { e.exec("UPDATE turns SET delivery='ok' WHERE id=?", turn) })
	if err := e.interrupt(); err != nil || e.escs() != 1 || e.status(turn) != "failed" {
		t.Fatal(err)
	}
}

func TestAnUnreadableArrivalSnapshotNeverSendsEsc(t *testing.T) {
	for _, table := range []string{"runs", "turns"} {
		e, _ := busy(t)
		e.exec("ALTER TABLE " + table + " RENAME TO hidden")
		body := reason(t, e.interrupt(), ports.LcUnavailable)
		if body["error"] != "interrupt_state_unavailable" || body["sent"] != false || e.escs() != 0 {
			t.Fatal(table, body)
		}
	}
}

func TestAnExternalTurnOpenedAfterArrivalIsStillWhatTheUserMeantToStop(t *testing.T) {
	e := newEnv(t)
	e.afterArrival(func() {
		e.turn("ext", "in_flight")
		e.exec("UPDATE turns SET origin='external' WHERE id='ext'")
	})
	if err := e.interrupt(); err != nil || e.escs() != 1 || e.status("ext") != "failed" {
		t.Fatal(err)
	}
}

func TestAnEscHerdrRefusedChangesNothing(t *testing.T) {
	e, turn := busy(t)
	e.h.escErr = &herdr.HerdrError{}
	reason(t, e.interrupt(), ports.LcUpstream)
	_, echo := e.s.pendingEcho("b")
	if e.status(turn) != "in_flight" || len(e.s.pending("b")) != 0 || echo {
		t.Fatal("nothing happened")
	}
}

func (e *env) unansweredInterrupt() {
	e.t.Helper()
	e.h.escErr = errors.New("timeout")
	body := reason(e.t, e.interrupt(), ports.LcConflict)
	if body["reason"] != "interrupt_unconfirmed" {
		e.t.Fatal(body)
	}
}

func (e *env) echo(ev FailureEvidence) (settled bool) {
	e.t.Helper()
	e.locked(func(ports.BotLockGuard) {
		turn, err := e.s.inFlight(bg, "r")
		if err != nil {
			e.t.Fatal(err)
		}
		if settled, err = e.s.SettleInterruptEchoLocked(bg, "b", "r", ev, turn); err != nil {
			e.t.Fatal(err)
		}
	})
	return settled
}

func TestAnUnansweredEscWaitsForItsEchoBeforeClosingAnything(t *testing.T) {
	e, turn := busy(t)
	e.unansweredInterrupt()
	if err := e.settleNow(); err != nil || e.status(turn) != "in_flight" {
		t.Fatal("time passing is not evidence", err)
	}
	if !e.echo(FailureEvidence{}) || e.status(turn) != "failed" || e.notes(turn) != InterruptNote || len(e.s.pending("b")) != 0 {
		t.Fatal(e.status(turn))
	}
}

func TestAnUnansweredEscOnATurnThatFinishedIsDropped(t *testing.T) {
	e, turn := busy(t)
	e.unansweredInterrupt()
	e.exec("UPDATE turns SET status='completed' WHERE id=?", turn)
	if err := e.settleNow(); err != nil || len(e.s.pending("b")) != 0 || e.notes(turn) != "" {
		t.Fatal(err)
	}
}

func TestAnUnansweredEscIsProvenByTheInterruptionTheTranscriptRecorded(t *testing.T) {
	e, turn := busy(t)
	e.transcript(promptLine("x", e.at(0)), escMarker(e.at(300)))
	e.h.escErr = errors.New("timeout")
	if err := e.interrupt(); err != nil || e.status(turn) != "failed" || e.notes(turn) != InterruptNote || len(e.s.pending("b")) != 0 || e.escs() != 1 {
		t.Fatal(err)
	}
}

func TestAnUnansweredEscIsClosedOnceTheTranscriptShowsItLanded(t *testing.T) {
	e, turn := busy(t)
	path := e.transcript(promptLine("x", e.at(0)))
	e.unansweredInterrupt()
	if err := e.settleNow(); err != nil || e.status(turn) != "in_flight" {
		t.Fatal(err)
	}
	appendLines(t, path, escMarker(e.at(0)))
	if err := e.settleNow(); err != nil || e.status(turn) != "failed" || e.notes(turn) != InterruptNote || e.escs() != 1 {
		t.Fatal(err)
	}
}

func TestAnOlderInterruptionInTheTranscriptDoesNotProveThisEsc(t *testing.T) {
	e, turn := busy(t)
	e.exec("UPDATE turns SET created_at=? WHERE id=?", e.at(0), turn)
	e.transcript(promptLine("old", e.at(-60000)), escMarker(e.at(-200)), promptLine("x", e.at(0)))
	e.unansweredInterrupt()
	if err := e.settleNow(); err != nil || e.status(turn) != "in_flight" {
		t.Fatal(err)
	}
}

func TestTheRetryAloneUnblocksTheQueueAfterALostInterruptWrite(t *testing.T) {
	e, turn := busy(t)
	e.loseTurnWrites()
	reason(t, e.interrupt(), ports.LcUncommitted)
	if err := e.settleNow(); err == nil || !e.s.Owes("b", turn) {
		t.Fatal("still owed while the DB refuses")
	}
	e.healTurnWrites()
	deadline := time.Now().Add(5 * time.Second)
	for e.status(turn) != "failed" || e.s.Owes("b", turn) {
		if time.Now().After(deadline) {
			t.Fatal("the background retry never settled it")
		}
		e.clock.Advance(time.Second)
		time.Sleep(5 * time.Millisecond)
	}
	if e.escs() != 1 {
		t.Fatal("a retry never presses keys")
	}
}

func TestAnAbortWhoseWriteWasLostIsNotReportedAsDone(t *testing.T) {
	e, turn := busy(t)
	e.loseTurnWrites()
	_, err := e.s.AbortTurns(bg, "b", nil)
	reason(t, err, ports.LcUpstream)
	e.healTurnWrites()
	if err := e.settleNow(); err != nil || e.status(turn) != "failed" || e.notes(turn) != abortNote(1) {
		t.Fatal(err, e.notes(turn))
	}
}

func TestWithAHealthyDBAnInterruptIsExactlyWhatItWas(t *testing.T) {
	e, turn := busy(t)
	if err := e.interrupt(); err != nil || e.status(turn) != "failed" || e.notes(turn) != InterruptNote || e.escs() != 1 || len(e.s.pending("b")) != 0 {
		t.Fatal(err)
	}
	if _, echo := e.s.pendingEcho("b"); !echo {
		t.Fatal("still expects the echo")
	}
}

func (e *env) unbound(id, createdAt string) {
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at, prompt_text) VALUES (?,'c','web','in_flight','pending',?,'先看這句')", id, createdAt)
}

const boot = "9999-01-01"

func TestASendNowCutOffByARestartIsClosedAsUnknown(t *testing.T) {
	e, turn := busy(t)
	e.unbound("orphan", e.at(0))
	if !e.restart().AdoptUnboundSendNows(bg, boot) {
		t.Fatal("not done")
	}
	if e.status("orphan") != "failed" || e.delivery("orphan") != "unknown" || !strings.Contains(e.notes("orphan"), "daemon 停了") || e.status(turn) != "in_flight" {
		t.Fatal(e.status("orphan"), e.notes("orphan"))
	}
}

func TestAfterARestartALandedSendNowTakesOverTheRun(t *testing.T) {
	e, turn := busy(t)
	e.unbound("orphan", e.at(-50))
	e.transcript(promptLine("x", e.at(-5000)), escMarker(e.at(-10)), promptLine("先看這句", e.at(-9)))
	if !e.restart().AdoptUnboundSendNows(bg, boot) {
		t.Fatal("not done")
	}
	if e.status("orphan") != "in_flight" || e.str("SELECT run_id FROM turns WHERE id='orphan'") != "r" || e.status(turn) != "failed" || e.notes(turn) != SendNowNote {
		t.Fatal(e.status("orphan"), e.notes(turn))
	}
	if strings.Join(e.w.deliveries, ",") != "orphan:ok" {
		t.Fatal(e.w.deliveries)
	}
}

func TestAfterARestartASendNowWithoutProofStaysUnknown(t *testing.T) {
	e, turn := busy(t)
	e.unbound("orphan", e.at(-50))
	e.transcript(promptLine("先看這句", e.at(-60000)), promptLine("x", e.at(-5000)))
	e.restart().AdoptUnboundSendNows(bg, boot)
	if e.status("orphan") != "failed" || e.delivery("orphan") != "unknown" || e.status(turn) != "in_flight" {
		t.Fatal(e.status("orphan"))
	}
}

func (e *env) adoptOnRestart(turn string) bool {
	e.t.Helper()
	s := e.restart()
	run, err := s.activeRun(bg, "b")
	if err != nil {
		e.t.Fatal(err)
	}
	row, err := s.inFlight(bg, "r")
	if err != nil || row == nil || row.ID != turn {
		e.t.Fatal(row, err)
	}
	adopted, err := s.AdoptInterruptedOnRestart(bg, *run, *row)
	if err != nil {
		e.t.Fatal(err)
	}
	return adopted
}

func TestATurnInterruptedBeforeARestartIsClosedFromTheTranscript(t *testing.T) {
	e, turn := busy(t)
	e.w.sent = []string{"跑測試"}
	e.transcript(promptLine("跑測試", e.at(-5000)), escMarker(e.at(-1000)))
	if !e.adoptOnRestart(turn) || e.status(turn) != "failed" || e.notes(turn) != restartInterruptNote {
		t.Fatal(e.status(turn))
	}
}

func TestAnInterruptionAfterOurTurnFinishedDoesNotCloseItAtARestart(t *testing.T) {
	e, turn := busy(t)
	e.w.sent = []string{"跑測試"}
	e.transcript(promptLine("跑測試", e.at(-9000)), endTurnLine(e.at(-8000)), promptLine("lint", e.at(-3000)), escMarker(e.at(-1000)))
	if e.adoptOnRestart(turn) || e.status(turn) != "in_flight" {
		t.Fatal(e.status(turn))
	}
}

func TestATurnLeftInFlightOnAnEndedRunIsClosedAfterARestart(t *testing.T) {
	e, turn := busy(t)
	e.exec("UPDATE runs SET state='exited', ended_at='2026' WHERE id='r'")
	if !e.restart().AdoptTurnsOfEndedRuns(bg, boot) || e.status(turn) != "failed" || !strings.Contains(e.notes(turn), "已經結束") {
		t.Fatal(e.status(turn), e.notes(turn))
	}
}

func (e *env) endedAndUnbound() {
	e.exec("UPDATE runs SET state='exited', ended_at='2026' WHERE id='r'")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, ended_at) VALUES ('ra','api','exited','idle','2026','2026')")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('api-ended','capi','ra','web','in_flight','pending','2026'), ('api-unbound','capi',NULL,'web','in_flight','pending','2026'), ('cli-unbound','c',NULL,'web','in_flight','pending','2026')")
}

func TestRestartInterruptionGuardsPreserveAPIAndProcessCLI(t *testing.T) {
	e, turn := busy(t)
	e.endedAndUnbound()
	if !e.s.AdoptTurnsOfEndedRuns(bg, boot) || e.status(turn) != "failed" || e.status("api-ended") != "in_flight" {
		t.Fatal(e.status("api-ended"))
	}
	if !e.s.AdoptUnboundSendNows(bg, boot) || e.status("api-unbound") != "in_flight" || e.status("cli-unbound") != "failed" {
		t.Fatal(e.status("cli-unbound"))
	}
	e.exec("ALTER TABLE bots RENAME TO hidden_bots")
	if e.s.AdoptTurnsOfEndedRuns(bg, boot) || e.s.AdoptUnboundSendNows(bg, boot) || e.status("api-ended") != "in_flight" {
		t.Fatal("unreadable owners are not done")
	}
}

func TestMissingBotInterruptionDebtDoesNotBlockCLI(t *testing.T) {
	e, turn := busy(t)
	e.endedAndUnbound()
	e.exec("DELETE FROM bots WHERE id='api'")
	if e.s.AdoptTurnsOfEndedRuns(bg, boot) || e.s.AdoptUnboundSendNows(bg, boot) {
		t.Fatal("a missing owner is reported as unfinished")
	}
	if e.status("api-ended") != "in_flight" || e.status("api-unbound") != "in_flight" || e.status(turn) != "failed" || e.status("cli-unbound") != "failed" {
		t.Fatal("the CLI bot is still processed")
	}
}

func TestTwoOwedClosesForOneBotAreBothSettled(t *testing.T) {
	e, first := busy(t)
	e.loseTurnWrites()
	if e.s.FailInFlightOrOwe(bg, "r", "pane exited") == nil {
		t.Fatal("first is owed")
	}
	e.exec("UPDATE runs SET state='exited' WHERE id='r'")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r2','b','running','idle','t')")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('second','c','r2','web','in_flight','ok','t')")
	if e.s.FailInFlightOrOwe(bg, "r2", "pane exited") == nil {
		t.Fatal("second is owed")
	}
	e.healTurnWrites()
	if err := e.settleNow(); err != nil || e.status(first) != "failed" || e.status("second") != "failed" || len(e.s.pending("b")) != 0 {
		t.Fatal(err)
	}
}

func TestAnAgyInterruptThatFailsTheTurnReleasesItsStaleBusyStatusline(t *testing.T) {
	e, turn := busy(t)
	for range 2 {
		if err := e.s.CloseTurn(bg, "b", "r", turn, InterruptNote); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(e.w.agyCleared, ",") != turn {
		t.Fatal(e.w.agyCleared)
	}
}

type proof bool

func (p proof) Shows(context.Context) bool { return bool(p) }

func TestASendNowIsBoundToTheRunOnlyWhenProven(t *testing.T) {
	e, turn := busy(t)
	e.unbound("next", "2026")
	e.s.UnconfirmedSendNow("b", "r", turn, proof(false))
	if err := e.settleNow(); err != nil || e.status(turn) != "in_flight" {
		t.Fatal(err)
	}
	e.s.UnconfirmedSendNow("b", "r", turn, proof(true))
	if err := e.settleNow(); err != nil || e.status(turn) != "failed" || e.notes(turn) != SendNowNote {
		t.Fatal(err)
	}
}

func TestAnOwedSendNowCarriesItsDeliveryRecordToTheRetry(t *testing.T) {
	e, turn := busy(t)
	e.unbound("next", "2026")
	e.loseTurnWrites()
	if e.s.SendNowInterrupted(bg, "b", "r", turn, "next") == nil {
		t.Fatal("owed")
	}
	e.s.OweDelivery("b", "next", &DeliveryRecord{Stored: "ok", Verified: true}, "t")
	e.healTurnWrites()
	if err := e.settleNow(); err != nil || e.str("SELECT run_id FROM turns WHERE id='next'") != "r" || strings.Join(e.w.deliveries, ",") != "next:ok" {
		t.Fatal(err, e.w.deliveries)
	}
}

func TestAFirstSendCutOffByARestartAfterItsRunEndedTakesTheRestWithIt(t *testing.T) {
	for ended, want := range map[string]string{"2026-01-01T00:00:05.000Z": "unknown/0/1", "2026-01-01T00:00:01.000Z": "pending/1/0"} {
		e, turn := busy(t)
		e.exec("UPDATE runs SET state='exited', ended_at='" + ended + "' WHERE id='r'")
		e.exec("UPDATE turns SET status='failed', delivery='pending', awaits_start=1, created_at='2026-01-01T00:00:00.000Z' WHERE id='" + turn + "'")
		e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, awaits_start, created_at) VALUES ('rest','c','web','queued','pending',1,'2026-01-01T00:00:02.000Z')")
		if !e.restart().AdoptTurnsOfEndedRuns(bg, boot) {
			t.Fatal("not done")
		}
		var got string
		if err := e.store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(bg, "SELECT f.delivery || '/' || r.awaits_start || '/' || r.awaits_idle FROM turns f, turns r WHERE f.id=? AND r.id='rest'", turn)
			if err != nil {
				return err
			}
			defer rows.Close()
			rows.Next()
			return rows.Scan(&got)
		}); err != nil || got != want {
			t.Fatal(ended, got, want, err)
		}
	}
}
