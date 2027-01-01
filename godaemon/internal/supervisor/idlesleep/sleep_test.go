package idlesleep

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var bg = context.Background()

func TestTheSweepLeavesAShareBotRunningAndAwake(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("share-desk")
	e.provablyNoBackgroundWork(bot)
	execSQL(t, e.s, "INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?, 'restricted', '/tmp/share-desk', ?)", bot, db.Now())
	c := e.candidate(bot)
	if !c.IsShareBot || Decide(c, 90) != SkipShareBot {
		t.Fatalf("%+v", c)
	}
	e.d.sweep(bg, 90)
	e.assertLeftRunning(bot, "share bot")
}

func TestTheSweepKeepsAnExpertAdvisorAwakeAndStillCollectsAnIdleExecutor(t *testing.T) {
	e := newEnv(t)
	advisor, _ := e.idleBot("fb-scan")
	executor, _ := e.idleBot("fb-work")
	execSQL(t, e.s, "UPDATE projects SET mode='expert' WHERE id='p'")
	execSQL(t, e.s, "UPDATE bots SET role='advisor' WHERE id=?", advisor)
	execSQL(t, e.s, "UPDATE bots SET role='executor' WHERE id=?", executor)
	e.provablyNoBackgroundWork(advisor)
	e.provablyNoBackgroundWork(executor)
	if a := e.candidate(advisor); !a.IsExpertAdvisor || Decide(a, 90) != SkipExpertAdvisor {
		t.Fatalf("%+v", a)
	}
	if x := e.candidate(executor); x.IsExpertAdvisor {
		t.Fatalf("%+v", x)
	}
	e.d.sweep(bg, 90)
	e.assertLeftRunning(advisor, "expert advisor")
	if e.asleep(executor) == nil {
		t.Fatal("idle executor is collected")
	}
}

func TestOnlyAnExpertProjectKeepsItsAdvisorFromBeingCollected(t *testing.T) {
	e := newEnv(t)
	advisor, _ := e.idleBot("fb-scan")
	execSQL(t, e.s, "UPDATE bots SET role='advisor' WHERE id=?", advisor)
	e.provablyNoBackgroundWork(advisor)
	execSQL(t, e.s, "UPDATE projects SET work_mode=1 WHERE id='p'")
	if e.candidate(advisor).IsExpertAdvisor {
		t.Fatal("a work mode flag left on a parent_child project must not protect its advisor")
	}
	execSQL(t, e.s, "UPDATE projects SET mode='expert' WHERE id='p'")
	if a := e.candidate(advisor); !a.IsExpertAdvisor {
		t.Fatalf("%+v", a)
	}
}

func TestTheIdleClockOnTheCandidateList(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("alfa")
	c := e.candidate(bot)
	if c.IdleMinutes < 120 || !c.Resumable || Decide(c, 90) != SkipNone {
		t.Fatalf("%+v", c)
	}
	if _, err := e.turns.InsertMessage(bg, e.conv(bot), nil, "user", "還在嗎", "web", false, nil); err != nil {
		t.Fatal(err)
	}
	c = e.candidate(bot)
	if c.IdleMinutes >= 1 || Decide(c, 90) != SkipStillWarm {
		t.Fatalf("%+v", c)
	}
}

func TestBothHalvesOfTheManagerAreSkippedOnTheCandidateList(t *testing.T) {
	e := newEnv(t)
	patrol, _ := e.idleBot("patrol")
	responder, _ := e.idleBot("responder")
	execSQL(t, e.s, "INSERT INTO supervisors (id, bot_id, created_at, updated_at) VALUES ('AGM',?,?,?)", patrol, db.Now(), db.Now())
	execSQL(t, e.s, "INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder',?,?,?)", responder, db.Now(), db.Now())
	for _, id := range []string{patrol, responder} {
		if c := e.candidate(id); !c.IsSupervisor || Decide(c, 90) != SkipSupervisor {
			t.Fatalf("%s: %+v", id, c)
		}
	}
}

func TestABotThatGotWorkAfterTheLastCheckIsNotPutToSleep(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("charlie")
	stale := e.staleCand(bot)
	turn := db.NewULID()
	execSQL(t, e.s, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,?,?,'web','in_flight','ok',?)", turn, e.conv(bot), run, db.Now())
	e.d.sleepOne(bg, stale, 90)
	if e.turns.stops != 0 {
		t.Fatal("the turn that just went in must not be stopped")
	}
	e.assertLeftRunning(bot, "got work after the last check")
	longAgo := time.Now().Add(-120 * time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	execSQL(t, e.s, "UPDATE turns SET status='completed', created_at=?, completed_at=? WHERE id=?", longAgo, longAgo, turn)
	e.d.sleepOne(bg, stale, 90)
	if e.asleep(bot) == nil || activeRun(t, e.s, bot) != nil {
		t.Fatal("an idle bot still sleeps")
	}
}

func TestIdleSleepKeepsTheSessionFromTheRunItStops(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("session-refresh")
	execSQL(t, e.s, "UPDATE runs SET native_session_id='stale-session' WHERE id=?", run)
	e.provablyNoBackgroundWork(bot)
	e.arm("idle_sleep_before_sleep_one", bot, func() {
		execSQL(t, e.s, "UPDATE runs SET native_session_id='current-session' WHERE id=?", run)
	})
	e.d.sweep(bg, math.MinInt64)
	m := e.asleep(bot)
	if m == nil || m.Session == nil || *m.Session != "current-session" {
		t.Fatalf("wake must resume the session on the run that was actually stopped: %+v", m)
	}
}

func TestAStatusChangeThatLandsAfterTheLastCheckKeepsTheBotAwake(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("delta")
	stale := e.staleCand(bot)
	e.arm("idle_sleep.marked", bot, func() {
		execSQL(t, e.s, "UPDATE runs SET agent_status='working' WHERE id=?", run)
		ObserveStatus(run, "working")
	})
	e.d.sleepOne(bg, stale, 90)
	e.assertLeftRunning(bot, "status changed after the mark")
}

func TestAStopThatClosedThePaneButCouldNotRecordItIsStillAsleep(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("foxtrot")
	c := e.candidate(bot)
	e.turns.stop = stopUncommitted
	e.d.sleepOne(bg, c, 90)
	if e.runState(run) != "stopping" || e.asleep(bot) == nil {
		t.Fatalf("state=%s marker=%v", e.runState(run), e.asleep(bot))
	}
	if ok, err := e.wake(bot); ok || err != nil {
		t.Fatalf("wake: %v %v", ok, err)
	}
	if e.asleep(bot) == nil {
		t.Fatal("a stop not yet recorded must not clear the marker on wake")
	}
	execSQL(t, e.s, "UPDATE runs SET state='stopped' WHERE id=?", run)
	if activeRun(t, e.s, bot) != nil || e.asleep(bot) == nil {
		t.Fatal("after the retry records stopped, the bot is still asleep")
	}
}

func TestAStopThatCouldNotEvenStartLeavesTheBotAwakeAndUnmarked(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("golf")
	c := e.candidate(bot)
	e.turns.stop = stopRefused
	e.d.sleepOne(bg, c, 90)
	if r := activeRun(t, e.s, bot); r == nil || r.State != "running" {
		t.Fatalf("%+v", r)
	}
	if e.asleep(bot) != nil {
		t.Fatal("not stopped means not asleep")
	}
}

func TestAStopHerdrCouldNotConfirmKeepsTheBotMarkedAsleep(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("oscar")
	stale := e.staleCand(bot)
	e.turns.stop = stopUnconfirmed
	e.d.sleepOne(bg, stale, 90)
	if e.runState(run) != "stopping" || e.asleep(bot) == nil {
		t.Fatalf("state=%s", e.runState(run))
	}
	execSQL(t, e.s, "UPDATE runs SET state='exited' WHERE id=?", run)
	if ok, err := e.wake(bot); !ok || err != nil {
		t.Fatalf("wake: %v %v", ok, err)
	}
	if !e.turns.startedWithResume("sid-1") {
		t.Fatal("woke with the same session")
	}
}

func TestAWorkingStatusThatCouldNotBeWrittenIsNotReadAsIdle(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("echo")
	ObserveStatus(run, "working")
	c := e.candidate(bot)
	e.d.sleepOne(bg, c, 90)
	e.assertLeftRunning(bot, "event stream says working, DB still idle")
}

func TestAnIdleWrittenByReconcileAfterAMissedIdleEventLetsTheBotSleep(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("romeo")
	e.provablyNoBackgroundWork(bot)
	ObserveStatus(run, "working")
	execSQL(t, e.s, "UPDATE runs SET agent_status='working' WHERE id=?", run)
	time.Sleep(20 * time.Millisecond)
	execSQL(t, e.s, "UPDATE runs SET agent_status='idle' WHERE id=?", run)
	e.d.sweep(bg, 90)
	if e.asleep(bot) == nil || activeRun(t, e.s, bot) != nil {
		t.Fatal("DB changed after the stale working event: sleep")
	}
}

func TestWakingABotThatIsActuallyRunningOnlyClearsTheMark(t *testing.T) {
	e := newEnv(t)
	seedBot(t, e.s, "bravo", "bravo")
	execSQL(t, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-bravo','bravo','running','idle',?)", db.IsoIn(-60))
	execSQL(t, e.s, "INSERT INTO bot_sleeps (bot_id, idle_minutes, reason, slept_at) VALUES ('bravo', 99, 'idle', ?)", db.IsoIn(-120))
	if ok, err := e.wake("bravo"); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if e.asleep("bravo") != nil || activeRun(t, e.s, "bravo") == nil || len(e.turns.starts) != 0 {
		t.Fatal("only the stale mark is cleared")
	}
	if ok, _ := e.wake("bravo"); ok {
		t.Fatal("second wake is a no-op")
	}
}

func TestFailedLookupsRightBeforeTheStopKeepTheBotRunning(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("delta2")
	stale := e.staleCand(bot)
	e.provablyNoBackgroundWork(bot)
	e.close()
	e.d.sleepOne(bg, stale, 90)
	e.d.sweep(bg, 90)
	if e.turns.stops != 0 {
		t.Fatal("unreadable evidence must never stop the bot")
	}
}

func TestABackgroundInspectionThatFailsNeverBecomesPermissionToStop(t *testing.T) {
	for _, what := range []string{"no_shell_pid", "shell_not_in_tree", "no_pane_id", "no_herdr_client", "pane_shell_error", "ps_error"} {
		e := newEnv(t)
		bot, run := e.idleBot("golf-" + what)
		switch what {
		case "shell_not_in_tree":
			e.provablyNoBackgroundWork(bot)
			e.panes.pids["pane-"+bot] = 2_147_000_000
		case "no_pane_id":
			e.provablyNoBackgroundWork(bot)
			execSQL(t, e.s, "UPDATE runs SET pane_id=NULL WHERE id=?", run)
		case "no_herdr_client":
			e.panes.err = ErrNoHerdrClient
		case "pane_shell_error":
			e.panes.err = errors.New("herdr socket gone")
		case "ps_error":
			e.provablyNoBackgroundWork(bot)
			e.probes.err = errors.New("ssh: timed out")
		}
		r := activeRun(t, e.s, bot)
		w := e.d.inspectBackground(bg, *r)
		if w.Kind != BackgroundUnknown {
			t.Fatalf("%s: want Unknown, got %+v", what, w)
		}
		e.d.sweep(bg, 90)
		e.assertLeftRunning(bot, what)
		if e.turns.stops != 0 {
			t.Fatalf("%s: must not touch the agent", what)
		}
	}
}

func TestAFailedDirectStartKeepsTheSleepMarkerForTheNextWake(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("retry-sleep")
	e.d.sleepOne(bg, e.staleCand(bot), 90)
	marker := e.asleep(bot)
	if marker == nil {
		t.Fatal("sleep marker")
	}
	e.turns.startErrs = []error{&ports.LcError{Kind: ports.LcUpstream, Message: "agent.start refused"}}
	if _, err := e.wake(bot); err == nil {
		t.Fatal("refused start is an error")
	}
	if m := e.asleep(bot); m == nil || m.SleptAt != marker.SleptAt {
		t.Fatal("the marker survives a failed start")
	}
	if ok, err := e.wake(bot); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if !e.turns.startedWithResume("sid-1") || e.asleep(bot) != nil {
		t.Fatal("resumed and marker cleared")
	}
}

func TestSleepingALiveRunReplacesTheSessionLeftByAnOlderMarker(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("stale-marker")
	execSQL(t, e.s, "INSERT INTO bot_sleeps (bot_id,native_session_id,idle_minutes,slept_at) VALUES (?,'old-session',90,?)", bot, db.Now())
	e.d.sleepOne(bg, e.staleCand(bot), 90)
	if activeRun(t, e.s, bot) != nil {
		t.Fatal("stopped")
	}
	if ok, err := e.wake(bot); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if !e.turns.startedWithResume("sid-1") {
		t.Fatal("resumes the session of the run that was stopped")
	}
}

func TestAWakeThatCannotResumeStartsAFreshConversation(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("fresh")
	e.d.sleepOne(bg, e.staleCand(bot), 90)
	e.turns.startErrs = []error{&ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"reason": "cannot_resume", "resume_reason": "transcript_missing"}}}
	if ok, err := e.wake(bot); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if len(e.turns.starts) != 2 || e.turns.starts[1].ResumeNative {
		t.Fatalf("second start is a plain start: %+v", e.turns.starts)
	}
	if e.asleep(bot) != nil {
		t.Fatal("marker cleared")
	}
}

func TestAWakeBetweenTheMarkAndTheStopWaitsForTheStopAndThenResumes(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("juliet")
	stale := e.staleCand(bot)
	type res struct {
		ok  bool
		err error
	}
	done := make(chan res, 1)
	finishedInside := false
	e.arm("idle_sleep.marked", bot, func() {
		go func() {
			ok, err := e.wake(bot)
			done <- res{ok, err}
		}()
		select {
		case r := <-done:
			finishedInside = true
			done <- r
		case <-time.After(300 * time.Millisecond):
		}
	})
	e.d.sleepOne(bg, stale, 90)
	if finishedInside {
		t.Fatal("wake must not finish while the sweep holds the lock")
	}
	r := <-done
	if !r.ok || r.err != nil {
		t.Fatalf("%+v", r)
	}
	if !e.turns.startedWithResume("sid-1") || e.asleep(bot) != nil || activeRun(t, e.s, bot) == nil {
		t.Fatal("resumed after the stop")
	}
}

func TestAnAssignmentThatAppearsAfterTheLastCheckKeepsTheBotAwake(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("lima")
	stale := e.staleCand(bot)
	execSQL(t, e.s, `INSERT INTO supervisor_assignments
               (id, supervisor_id, request_id, target_bot_id, client_request_id, text, status, attempts, expects_review, created_at, updated_at)
             VALUES (?, 'AGM', NULL, ?, ?, '接手這張', 'queued', 0, 1, ?, ?)`, db.NewULID(), bot, db.NewULID(), db.Now(), db.Now())
	e.d.sleepOne(bg, stale, 90)
	e.assertLeftRunning(bot, "assignment after the last check")
}

func (e *env) watchTheMark(bot string) *bool {
	hit := false
	e.arm("idle_sleep.marked", bot, func() { hit = true })
	return &hit
}

func TestABotTheEventStreamSaysIsBusyIsNeverEvenMarkedAsleep(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("nadia")
	stale := e.staleCand(bot)
	hit := e.watchTheMark(bot)
	ObserveStatus(run, "working")
	e.d.sleepOne(bg, stale, 90)
	if *hit {
		t.Fatal("blocked before the mark")
	}
	e.assertLeftRunning(bot, "event stream busy")
}

func TestABusyEventBetweenTheMarkAndTheStopTakesTheMarkBack(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("oscar2")
	stale := e.staleCand(bot)
	hit := false
	e.arm("idle_sleep.marked", bot, func() {
		hit = true
		ObserveStatus(run, "working")
	})
	e.d.sleepOne(bg, stale, 90)
	if !hit {
		t.Fatal("precondition: reached the mark")
	}
	e.assertLeftRunning(bot, "busy after the mark")
}

func TestAQueuedMessageThatArrivesAfterThePlanIsNeverMarkedAsleep(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("peggy")
	stale := e.staleCand(bot)
	execSQL(t, e.s, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,?,?,'web','queued','pending',?)",
		db.NewULID(), e.conv(bot), run, time.Now().Add(-120*time.Minute).UTC().Format(time.RFC3339))
	hit := e.watchTheMark(bot)
	e.d.sleepOne(bg, stale, 90)
	if *hit {
		t.Fatal("blocked before the mark")
	}
	e.assertLeftRunning(bot, "queued message")
}

func TestATurnThatStartedAndFinishedAfterTheBackgroundCheckKeepsTheBotAwake(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("mike")
	stale := e.staleCand(bot)
	execSQL(t, e.s, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES (?,?,?,'web','completed','ok',?,?)",
		db.NewULID(), e.conv(bot), run, db.Now(), db.Now())
	e.d.sleepOne(bg, stale, 90)
	e.assertLeftRunning(bot, "a turn came and went")
}

func TestAParentWhoseChildrenAreStillRunningIsNotPutToSleep(t *testing.T) {
	e := newEnv(t)
	parent, _ := e.idleBot("papa")
	e.provablyNoBackgroundWork(parent)
	execSQL(t, e.s, "INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, parent_bot_id, created_at) VALUES ('kid','p','papa-kid','claude','[]',0,1,'tok-kid','child',?,?)", parent, db.Now())
	execSQL(t, e.s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r-kid','kid','running','working',?)", db.Now())
	e.d.sweep(bg, 90)
	e.assertLeftRunning(parent, "child still running")
	execSQL(t, e.s, "UPDATE runs SET state='exited', ended_at=? WHERE id='r-kid'", db.Now())
	e.d.sweep(bg, 90)
	if e.asleep(parent) == nil {
		t.Fatal("no live children: sleep")
	}
}

func TestOnceTheInspectionProvesThereIsNoBackgroundWorkTheBotSleeps(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.idleBot("india")
	e.provablyNoBackgroundWork(bot)
	e.d.sweep(bg, 90)
	if e.asleep(bot) == nil || activeRun(t, e.s, bot) != nil {
		t.Fatal("proved clean: sleep")
	}
}

func TestWorkTheWebShowsAsRunningKeepsTheBotAwakeButACleanReportDoesNotRelaxTheProcessTree(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("india2")
	e.provablyNoBackgroundWork(bot)
	e.jobs.record(run, 1)
	e.d.sweep(bg, 90)
	e.assertLeftRunning(bot, "web shows 1 background job")

	e = newEnv(t)
	bot, run = e.idleBot("juliet2")
	e.provablyNoBackgroundWork(bot)
	e.jobs.record(run, 0)
	e.d.sweep(bg, 90)
	if e.asleep(bot) == nil {
		t.Fatal("clean account and clean tree: sleep")
	}

	e = newEnv(t)
	bot, run = e.idleBot("kilo2")
	e.panes.pids["pane-"+bot] = shellPID
	e.probes.tree = "  900     1  4000 herdr\n 4242   900  8000 -zsh\n 4300  4242  8000 bash -c cargo build\n"
	e.jobs.record(run, 0)
	e.d.sweep(bg, 90)
	e.assertLeftRunning(bot, "account says none, tree says running")
}

func TestABackgroundHookReportArrivingAfterInspectionBlocksIdleSleep(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleBot("hotel-late-hook")
	e.provablyNoBackgroundWork(bot)
	e.arm("idle_sleep_before_sleep_one", bot, func() { e.jobs.record(run, 1) })
	e.d.sweep(bg, 90)
	e.assertLeftRunning(bot, "late hook report")
}

func TestTickIsOffWhenTheDaemonIsShuttingDown(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	spawned := false
	e.d.Tick(ctx, func(func()) { spawned = true })
	if spawned {
		t.Fatal("no sweep after shutdown")
	}
}
