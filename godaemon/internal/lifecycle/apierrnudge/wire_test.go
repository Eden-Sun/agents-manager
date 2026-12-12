package apierrnudge

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const cutErr = "API Error: Connection lost mid-response. Please try again."

type nudged struct{ conv, bot, text, crid, from string }

type wired struct {
	t       *testing.T
	store   *db.CoreStore
	raw     *sql.DB
	s       *Service
	clock   *portstest.FakeClock
	hold    *time.Time
	nudges  []nudged
	flushed []ports.BotID
}

func cutWorld(t *testing.T, err string, crid string) *wired {
	t.Helper()
	cridSQL := "NULL"
	if crid != "" {
		cridSQL = "'" + crid + "'"
	}
	store, path := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','ae','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, turn_error) VALUES ('r1','b1','running','idle','pane-b1','2026-11-04T00:00:00Z','`+err+`');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c1','b1','t');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, client_request_id, created_at) VALUES ('t1','c1','r1','web','failed','ok',`+cridSQL+`,'2026-11-04T00:00:01Z');
`)
	raw, e := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { raw.Close() })
	w := &wired{t: t, store: store, raw: raw, clock: portstest.NewFakeClock(1_790_000_000_000)}
	w.s = Wire{
		DB:    store,
		Clock: w.clock,
		Locks: portstest.NewFakeBotLock(),
		HoldOf: func(ports.BotID) (time.Time, bool) {
			if w.hold == nil {
				return time.Time{}, false
			}
			return *w.hold, true
		},
		QueueNudge: func(_ context.Context, conv, bot, text, crid, from string) (string, error) {
			w.nudges = append(w.nudges, nudged{conv, bot, text, crid, from})
			return "n1", nil
		},
		FlushQueue: func(bot ports.BotID) { w.flushed = append(w.flushed, bot) },
	}.Service()
	return w
}

func (w *wired) exec(query string) {
	w.t.Helper()
	if _, err := w.raw.Exec(query); err != nil {
		w.t.Fatal(err)
	}
}

func (w *wired) arm() { w.s.Arm(context.Background(), "b1", "r1") }

func (w *wired) check() bool { return w.s.Check(context.Background(), "b1") }

func TestATransientCutIsNudgedOnceWithTheDaemonAsSender(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	w.arm()
	if !w.check() {
		t.Fatal("an idle bot cut by a transient error is nudged")
	}
	if len(w.nudges) != 1 {
		t.Fatal(w.nudges)
	}
	n := w.nudges[0]
	if !strings.Contains(n.text, "API 斷線截斷") || !strings.Contains(n.text, "Connection lost") {
		t.Fatal(n.text)
	}
	if n.from != agentrelay.DaemonSender || n.crid != CRIDPrefix+"t1" || n.conv != "c1" || n.bot != "b1" {
		t.Fatalf("%+v", n)
	}
	if len(w.flushed) != 1 || w.flushed[0] != "b1" {
		t.Fatal("the queue is flushed after the nudge", w.flushed)
	}
	w.arm()
	if w.check() || len(w.nudges) != 1 {
		t.Fatal("the same cut is nudged once")
	}
}

func TestNonTransientErrorsAreNotArmed(t *testing.T) {
	for _, err := range []string{"API Error: 400 invalid_request_error", "You''ve reached your Fable limit. Run /usage-credits", "API Error: 403 Forbidden"} {
		w := cutWorld(t, err, "")
		w.arm()
		if w.check() || len(w.nudges) != 0 {
			t.Fatal(err)
		}
	}
}

func TestOnlyAClaudeBotIsArmed(t *testing.T) {
	for _, kind := range []string{"codex", "agy", "grok"} {
		w := cutWorld(t, cutErr, "")
		w.exec("UPDATE bots SET kind='" + kind + "' WHERE id='b1'")
		w.arm()
		if w.check() || len(w.nudges) != 0 {
			t.Fatal(kind)
		}
	}
}

func TestACutNudgeIsNotNudgedAgain(t *testing.T) {
	w := cutWorld(t, cutErr, CRIDPrefix+"prev")
	w.arm()
	if w.check() || len(w.nudges) != 0 {
		t.Fatal("a nudge cut short is not nudged again")
	}
}

func TestActivityInTheWindowCancels(t *testing.T) {
	cases := map[string]func(w *wired){
		"working":  func(w *wired) { w.exec("UPDATE runs SET agent_status='working' WHERE id='r1'") },
		"blocked":  func(w *wired) { w.exec("UPDATE runs SET agent_status='blocked' WHERE id='r1'") },
		"new_turn": func(w *wired) { w.addTurn("t2", "completed") },
		"queued":   func(w *wired) { w.addTurn("t2", "queued") },
		"in_flight": func(w *wired) {
			w.addTurn("t2", "in_flight")
		},
		"interrupt": func(w *wired) {
			at := w.clock.Now()
			w.hold = &at
		},
		"cleared":   func(w *wired) { w.exec("UPDATE runs SET turn_error=NULL WHERE id='r1'") },
		"blank":     func(w *wired) { w.exec("UPDATE runs SET turn_error='  ' WHERE id='r1'") },
		"other_run": func(w *wired) { w.exec("UPDATE runs SET state='exited' WHERE id='r1'") },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			w := cutWorld(t, cutErr, "")
			w.arm()
			change(w)
			if w.check() || len(w.nudges) != 0 {
				t.Fatal(name)
			}
		})
	}
}

func TestAnInterruptBeforeTheCutDoesNotCancel(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	before := w.clock.Now().Add(-time.Second)
	w.hold = &before
	w.arm()
	if !w.check() {
		t.Fatal("an older interrupt does not cancel a newer cut")
	}
}

func TestAQueuedTurnOfAnotherBotDoesNotCancel(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	w.exec(`INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','other','claude','h2','t');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c2','b2','t');
INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('q2','c2','web','queued','ok','2026-11-04T00:00:02Z');`)
	w.arm()
	if !w.check() {
		t.Fatal("only this bot's queue counts")
	}
}

func (w *wired) addTurn(id, status string) {
	w.t.Helper()
	w.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('" + id + "','c1','r1','web','" + status + "','ok','2026-11-04T00:00:02Z')")
}

func TestTheWaitedCheckRunsOnlyWhileTheSameTurnIsArmed(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	var spawned []func()
	w.s.d.Go = func(fn func()) { spawned = append(spawned, fn) }
	w.arm()
	if len(spawned) != 1 {
		t.Fatal("arming schedules one waited check", len(spawned))
	}
	w.s.Cancel("b1")
	done := make(chan struct{})
	go func() { spawned[0](); close(done) }()
	w.clock.BlockUntilWaiters(1)
	w.clock.Advance(Wait)
	<-done
	if len(w.nudges) != 0 {
		t.Fatal("a cancelled nudge is not sent when the wait ends")
	}
}

func TestTheWaitedCheckSendsTheNudgeAfterTheWait(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	var spawned []func()
	w.s.d.Go = func(fn func()) { spawned = append(spawned, fn) }
	w.arm()
	done := make(chan struct{})
	go func() { spawned[0](); close(done) }()
	w.clock.BlockUntilWaiters(1)
	if len(w.nudges) != 0 {
		t.Fatal("nothing is sent before the wait")
	}
	w.clock.Advance(Wait)
	<-done
	if len(w.nudges) != 1 {
		t.Fatal(w.nudges)
	}
}

func TestTheWiredWaitAndLockFollowTheContext(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	done := make(chan bool)
	go func() { done <- w.s.d.Sleep(context.Background(), time.Second) }()
	w.clock.BlockUntilWaiters(1)
	w.clock.Advance(time.Second)
	if !<-done {
		t.Fatal("an elapsed wait reports true")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if w.s.d.Sleep(ctx, Wait) {
		t.Fatal("a cancelled wait reports false")
	}
	if unlock, err := w.s.d.LockBot(ctx, "b1"); err == nil || unlock != nil {
		t.Fatal("a cancelled lock is an error")
	}
	unlock, err := w.s.d.LockBot(context.Background(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	again, err := w.s.d.LockBot(context.Background(), "b1")
	if err != nil {
		t.Fatal("the lock is released by the returned unlock", err)
	}
	again()
}

func TestAWireWithoutAnInterruptSourceNeverHolds(t *testing.T) {
	store, _ := testdb.ShadowStore(t, "")
	s := Wire{DB: store, Clock: portstest.NewFakeClock(1)}.Service()
	in, err := s.d.VerdictInput(context.Background(), "nobody", Armed{})
	if err != nil || in.HoldAt != nil || in.Run != nil {
		t.Fatalf("%+v %v", in, err)
	}
}

func TestANudgeIsNotQueuedWhenItsConversationCannotBeCreated(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	w.exec("DELETE FROM conversations; CREATE TRIGGER refuse BEFORE INSERT ON conversations BEGIN SELECT RAISE(ABORT, 'injected'); END")
	turn, err := w.s.d.QueueNudge(context.Background(), "b1", "x", CRIDPrefix+"t1")
	if err == nil || turn != "" || len(w.nudges) != 0 {
		t.Fatal(turn, err, w.nudges)
	}
}

func TestFactsAreEmptyWithoutTheRunOrItsTurns(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	f := Facts{DB: w.store}
	if got, err := f.ArmFacts(context.Background(), "b1", "nope"); err != nil || got != nil {
		t.Fatal(got, err)
	}
	w.exec("DELETE FROM turns")
	if got, err := f.ArmFacts(context.Background(), "b1", "r1"); err != nil || got != nil {
		t.Fatal("a run without turns has nothing to arm", got, err)
	}
}

func TestArmFactsReportAnUnreadableRun(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	w.exec("ALTER TABLE runs RENAME TO runs_gone")
	if got, err := (Facts{DB: w.store}).ArmFacts(context.Background(), "b1", "r1"); err == nil || got != nil {
		t.Fatal(got, err)
	}
}

func TestFactsReportUnreadableTables(t *testing.T) {
	for name, break_ := range map[string]string{
		"runs":          "ALTER TABLE runs RENAME TO runs_gone",
		"turns":         "ALTER TABLE turns RENAME TO turns_gone",
		"conversations": "ALTER TABLE conversations RENAME TO conversations_gone",
	} {
		t.Run(name, func(t *testing.T) {
			w := cutWorld(t, cutErr, "")
			w.arm()
			w.exec(break_)
			if _, err := w.s.d.VerdictInput(context.Background(), "b1", Armed{RunID: "r1", TurnID: "t1"}); err == nil {
				t.Fatal("an unreadable table is an error")
			}
			if w.check() || len(w.nudges) != 0 {
				t.Fatal("no nudge on a read error")
			}
		})
	}
}

func TestAStopFailureStartsOneCaptureWhenAGoroutineRunnerIsSet(t *testing.T) {
	w := cutWorld(t, cutErr, "")
	var spawned []func()
	w.s.d.Go = func(fn func()) { spawned = append(spawned, fn) }
	w.s.AfterAPIStopFailure("b1", "r1")
	if len(spawned) != 1 || !w.s.d.State.StillPending("b1", "r1") {
		t.Fatal(len(spawned))
	}
	w.s.CancelAPIErrorNudge("b1")
}
