package start

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const waitText = "幫我看一下這個"

func (e *env) noSpawns() *[]string {
	var names []string
	e.svc.spawn = func(_ context.Context, name string, _ func(context.Context)) { names = append(names, name) }
	return &names
}

func (e *env) started() int { return len(e.sw.herdr.callsTo("agent.start")) }

func (e *env) turnByCRID(crid string) (status, awaits, runID, startErr string) {
	e.t.Helper()
	row := e.strings("SELECT status FROM turns WHERE client_request_id=?", crid)
	if len(row) == 0 {
		e.t.Fatalf("no turn %s", crid)
	}
	status = str(row[0])
	awaits = str(e.strings("SELECT awaits_start FROM turns WHERE client_request_id=?", crid)[0])
	runID = str(e.strings("SELECT run_id FROM turns WHERE client_request_id=?", crid)[0])
	startErr = str(e.strings("SELECT start_error FROM turns WHERE client_request_id=?", crid)[0])
	return
}

func TestNativeAPIStartSendRefusesBeforeWriteAndPreservesWaitingDebt(t *testing.T) {
	e := newEnv(t, "")
	spawns := e.noSpawns()
	api := e.bot("api", "claude-api")
	_, err := e.svc.PromptStarting(context.Background(), api.ID, waitText, db.NewULID(), nil, Relay{})
	if lcKind(err) != ports.LcBad || lcBody(err)["message"] != "api_native_prompt_unsupported" && !strings.Contains(err.Error(), "api_native_prompt_unsupported") {
		t.Fatal(err)
	}
	if e.count("SELECT COUNT(*) FROM turns") != 0 {
		t.Fatal("寫了東西")
	}
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, created_at, prompt_text, awaits_start) VALUES (?,?,'web','queued','pending','debt',?,?,1)", db.NewULID(), e.conv(api.ID), db.Now(), waitText)
	if n := e.svc.ResumeAfterBoot(context.Background(), "local"); n != 0 {
		t.Fatal(n)
	}
	if st, aw, _, _ := e.turnByCRID("debt"); st != "queued" || aw != "1" || e.activeRun(api.ID) != nil {
		t.Fatal(st, aw)
	}
	if _, err := e.svc.PromptStarting(context.Background(), "missing", waitText, db.NewULID(), nil, Relay{}); err == nil {
		t.Fatal("missing bot must fail")
	}
	bot := e.bot("native", "claude")
	out, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, db.NewULID(), nil, Relay{QueueClass: ports.QueueClassUser})
	if err != nil || out.Delivery != "queued" || len(*spawns) != 1 {
		t.Fatal(err, out, *spawns)
	}
}

func TestADelayedKickAfterWithdrawalDoesNotRestartTheStoppedBot(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("withdrawn", "claude")
	e.svc.StartForWaiting(context.Background(), bot.ID)
	if e.started() != 0 || e.activeRun(bot.ID) != nil {
		t.Fatal("沒有等著送的就不起")
	}
}

func TestADisabledScheduleDoesNotWakeItsBotOnADelayedKickOrBoot(t *testing.T) {
	e := newEnv(t, "")
	e.noSpawns()
	bot := e.bot("disabled-before-kick", "claude")
	out, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "disabled-before-kick", nil, Relay{QueueClass: ports.QueueClassUser})
	if err != nil {
		t.Fatal(err)
	}
	id, now := db.NewULID(), db.Now()
	e.exec("INSERT INTO schedules (id,project_id,bot_id,name,prompt,mode,tz,spec_json,enabled,created_at,updated_at) VALUES (?,?,?,'schedule',?,'once','UTC','{}',0,?,?)", id, "p", bot.ID, waitText, now, now)
	e.exec("INSERT INTO schedule_occurrences (id,schedule_id,source,scheduled_for,generation,bot_id,prompt,status,turn_id,created_at,updated_at) VALUES (?,?,'scheduled',?,1,?,?,'queued',?,?,?)", db.NewULID(), id, now, bot.ID, waitText, out.TurnID, now, now)
	e.svc.StartForWaiting(context.Background(), bot.ID)
	if n := e.svc.ResumeAfterBoot(context.Background(), "local"); n != 0 || e.started() != 0 || e.activeRun(bot.ID) != nil {
		t.Fatal(n, e.started())
	}
}

func TestASendToAStoppedBotIsOnDiskBeforeAnyStartAndSurvivesARestart(t *testing.T) {
	e := newEnv(t, "")
	spawns := e.noSpawns()
	bot := e.bot("stopped", "claude")
	out, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-1", nil, Relay{QueueClass: ports.QueueClassUser})
	if err != nil || out.Delivery != "queued" {
		t.Fatal(err, out)
	}
	if st, aw, run, _ := e.turnByCRID("crid-1"); st != "queued" || aw != "1" || run != "" {
		t.Fatal(st, aw, run)
	}
	if e.count("SELECT COUNT(*) FROM messages WHERE turn_id=? AND role='user'", out.TurnID) != 1 {
		t.Fatal("message")
	}
	if e.started() != 0 || len(*spawns) != 1 || !e.svc.InProgress(bot.ID) {
		t.Fatal("請求裡不等啟動")
	}
	again, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-1", nil, Relay{QueueClass: ports.QueueClassUser})
	if err != nil || again.TurnID != out.TurnID || again.Delivery != "queued" {
		t.Fatal(err, again)
	}
	if e.count("SELECT COUNT(*) FROM messages WHERE role='user' AND content=?", waitText) != 1 {
		t.Fatal("沒有多一則")
	}
	e.svc.mu.Lock()
	e.svc.starting = map[ports.BotID]bool{}
	e.svc.mu.Unlock()
	if n := e.svc.ResumeAfterBoot(context.Background(), "local"); n != 1 {
		t.Fatal(n)
	}
	if n := e.svc.ResumeAfterBoot(context.Background(), "elsewhere"); n != 0 {
		t.Fatal(n)
	}
}

func TestAWaitingBotOnAnotherHostIsStartedOnlyByThatHostsBoot(t *testing.T) {
	e := newEnv(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('far', '/r/p', 'r', 'far', 't');")
	e.noSpawns()
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?,?,?,?,?,?)", id, "far", "remote-waiting", "claude", "h-"+id, db.Now())
	if _, err := e.svc.PromptStarting(context.Background(), id, waitText, "crid-far", nil, Relay{QueueClass: ports.QueueClassUser}); err != nil {
		t.Fatal(err)
	}
	e.svc.starting = map[ports.BotID]bool{}
	if n := e.svc.ResumeAfterBoot(context.Background(), "local"); n != 0 {
		t.Fatal("它不在本機")
	}
	if n := e.svc.ResumeAfterBoot(context.Background(), "far"); n != 1 {
		t.Fatal("那台自己的開機替它起")
	}
}

func TestAFailedStartKeepsTheSendWithItsReason(t *testing.T) {
	e := newEnv(t, "")
	e.noSpawns()
	bot := e.bot("ghosted", "claude")
	e.exec("UPDATE bots SET identity='ghost' WHERE id=?", bot.ID)
	if _, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-fail", nil, Relay{QueueClass: ports.QueueClassUser}); err != nil {
		t.Fatal(err)
	}
	e.svc.starting = map[ports.BotID]bool{}
	e.svc.StartForWaiting(context.Background(), bot.ID)
	st, _, _, why := e.turnByCRID("crid-fail")
	if st != "queued" || !strings.Contains(why, "ghost") || e.svc.InProgress(bot.ID) {
		t.Fatal(st, why)
	}
}

func TestARunningBotTakesTheNormalPath(t *testing.T) {
	e := newEnv(t, "")
	bot, _ := e.botWithRun("user", "claude", "idle")
	out, err := e.svc.PromptStartingOrQueue(context.Background(), bot.ID, waitText, "crid-running", nil, Relay{}, true)
	if err != nil || out.Delivery != "sent" || e.seen("prompt_from_api:true") != 1 {
		t.Fatal(err, out, e.events)
	}
	if e.count("SELECT COUNT(*) FROM turns WHERE awaits_start=1 AND client_request_id=?", "crid-running") != 0 {
		t.Fatal("走一般路徑")
	}
}

func TestAShareTokenForAnotherBotIsNotFound(t *testing.T) {
	e := newEnv(t, "")
	e.noSpawns()
	bot := e.bot("shared", "claude")
	e.rw.shares["tok"] = "someone-else"
	_, err := e.svc.PromptStartingOrQueueWithShareToken(context.Background(), bot.ID, waitText, "crid-s", nil, Relay{}, false, "tok")
	if lcKind(err) != ports.LcNotFound || e.count("SELECT COUNT(*) FROM turns") != 0 {
		t.Fatal(err)
	}
	e.rw.shares["tok"] = bot.ID
	out, err := e.svc.PromptStartingOrQueueWithShareToken(context.Background(), bot.ID, waitText, "crid-s", nil, Relay{QueueClass: ports.QueueClassUser}, false, "tok")
	if err != nil || out.Delivery != "queued" || e.seen("touch_share:"+bot.ID) != 1 {
		t.Fatal(err, out, e.events)
	}
}

func TestASleepingBotWokenForASendThatCouldNotRecordRunningIsNotAFailedStart(t *testing.T) {
	e := newEnv(t, "")
	e.noSpawns()
	bot := e.bot("sleepy", "claude")
	if _, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-sleep", nil, Relay{QueueClass: ports.QueueClassUser}); err != nil {
		t.Fatal(err)
	}
	run := db.NewULID()
	e.rw.wakeHook = func() {
		e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?,?,'starting','unknown',?)", run, bot.ID, db.Now())
	}
	e.rw.wakeErr = ports.NewLcUncommitted("start_state_uncommitted", run, "x", "y")
	e.svc.starting = map[ports.BotID]bool{}
	e.svc.StartForWaiting(context.Background(), bot.ID)
	if _, _, _, why := e.turnByCRID("crid-sleep"); why != "" || !e.svc.WatchingForRunning(run) {
		t.Fatal(why)
	}
}

func TestASendToAStoppedBotStartsItAndFlushesTheQueue(t *testing.T) {
	e := newEnv(t, "")
	e.noSpawns()
	bot := e.bot("cold", "claude")
	if _, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-cold", nil, Relay{QueueClass: ports.QueueClassUser}); err != nil {
		t.Fatal(err)
	}
	e.svc.starting = map[ports.BotID]bool{}
	e.svc.StartForWaiting(context.Background(), bot.ID)
	r := e.activeRun(bot.ID)
	if e.started() != 1 || r == nil || r.State != "running" || len(e.flushed) != 1 {
		t.Fatal(e.started(), r, e.flushed)
	}
	if st, _, _, why := e.turnByCRID("crid-cold"); st != "queued" || why != "" {
		t.Fatal(st, why)
	}
	e.svc.StartForWaiting(context.Background(), bot.ID)
	if e.started() != 1 {
		t.Fatal("再踢一次：不再起")
	}
}

func TestAPromptForAStoppedBotInAHandedOffProjectIsRefusedNotQueued(t *testing.T) {
	e := newEnv(t, "")
	spawns := e.noSpawns()
	bot := e.bot("handed", "claude")
	e.rw.handedOff = conflict("handed_off", nil)
	_, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-h", nil, Relay{QueueClass: ports.QueueClassUser})
	if r, _ := reasonBusy(t, err); r != "handed_off" {
		t.Fatal(r)
	}
	if e.count("SELECT COUNT(*) FROM turns") != 0 || e.count("SELECT COUNT(*) FROM messages") != 0 || len(*spawns) != 0 {
		t.Fatal("移交中什麼都不寫")
	}
	e.rw.handedOff = nil
	out, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-h", nil, Relay{QueueClass: ports.QueueClassUser})
	if err != nil || out.Delivery != "queued" {
		t.Fatal(err)
	}
}

func TestAnEmptyClientRequestIDIsRefused(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("x", "claude")
	if _, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, " ", nil, Relay{}); lcKind(err) != ports.LcBad {
		t.Fatal(err)
	}
}

func TestAMaintenanceRefusalStopsAStartingSend(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("m", "claude")
	e.rw.maint = conflict("maintenance", nil)
	if _, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-m", nil, Relay{}); lcKind(err) != ports.LcConflict || e.count("SELECT COUNT(*) FROM turns") != 0 {
		t.Fatal(err)
	}
}

func TestThreeSendsWaitForTheStartAndAFourthIsRefused(t *testing.T) {
	e := newEnv(t, "")
	spawns := e.noSpawns()
	bot := e.bot("waiting-three", "claude")
	send := func(crid string) (ports.PromptOut, error) {
		return e.svc.PromptStarting(context.Background(), bot.ID, waitText, crid, nil, Relay{QueueClass: ports.QueueClassUser})
	}
	first, err := send("w1")
	if err != nil {
		t.Fatal(err)
	}
	for _, crid := range []string{"w2", "w3"} {
		if _, err := send(crid); err != nil {
			t.Fatal(err)
		}
	}
	var got error
	e.svc.d.Prompts = capturingPrompts{Prompts: e.svc.d.Prompts, got: &got}
	if _, err := send("w4"); lcKind(err) != ports.LcConflict {
		t.Fatal(err)
	}
	var full *turnctl.UserQueueFull
	if !errors.As(got, &full) || full.Queued != 3 || full.Oldest != first.TurnID {
		t.Fatal(got)
	}
	if holder := full.Body()["holder"].(map[string]any)["kind"]; holder != "start" {
		t.Fatal(holder)
	}
	if again, err := send("w2"); err != nil || again.Delivery != "queued" {
		t.Fatal(err, again)
	}
	if e.count("SELECT COUNT(*) FROM turns WHERE status='queued' AND awaits_start=1") != 3 || len(*spawns) != 1 {
		t.Fatal("three rows, one start", *spawns)
	}
	if ids := e.svc.waitingTurns(context.Background(), bot.ID); len(ids) != 3 || ids[0] != first.TurnID {
		t.Fatal(ids)
	}
}

type capturingPrompts struct {
	Prompts
	got *error
}

func (c capturingPrompts) QueueInsertError(bot, conv string, err error) *ports.LcError {
	*c.got = err
	return c.Prompts.QueueInsertError(bot, conv, err)
}

func TestOnlyAStartThatNeverCameUpIsTriedAgainAtBoot(t *testing.T) {
	for name, c := range map[string]struct {
		run  string
		kick int
	}{
		"no start yet":                        {"", 1},
		"the start was cut off":               {"INSERT INTO runs (id,bot_id,state,started_at,ended_at) VALUES ('x',?,'exited','2020-01-01T00:00:00.000Z','2099-01-01T00:00:00.000Z')", 1},
		"it came up and then ended":           {"INSERT INTO runs (id,bot_id,state,agent_status,agent_status_since,up_at,started_at,ended_at) VALUES ('x',?,'exited','idle','2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z','2099-01-01T00:00:00.000Z')", 0},
		"an earlier run ended before that":    {"INSERT INTO runs (id,bot_id,state,agent_status,agent_status_since,up_at,started_at,ended_at) VALUES ('x',?,'exited','idle','2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z','2020-01-02T00:00:00.000Z')", 1},
		"its pane spoke but it never came up": {"INSERT INTO runs (id,bot_id,state,agent_status,agent_status_since,up_at,started_at,ended_at) VALUES ('x',?,'exited','working','2020-01-01T00:00:00.000Z',NULL,'2020-01-01T00:00:00.000Z','2099-01-01T00:00:00.000Z')", 1},
		"it came up with no status and ended": {"INSERT INTO runs (id,bot_id,state,agent_status,agent_status_since,up_at,started_at,ended_at) VALUES ('x',?,'exited','unknown',NULL,'2020-01-01T00:00:00.000Z','2020-01-01T00:00:00.000Z','2099-01-01T00:00:00.000Z')", 0},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, "")
			e.noSpawns()
			bot := e.bot("crashed", "claude")
			if _, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-boot", nil, Relay{QueueClass: ports.QueueClassUser}); err != nil {
				t.Fatal(err)
			}
			if c.run != "" {
				e.exec(c.run, bot.ID)
			}
			e.svc.starting = map[ports.BotID]bool{}
			if n := e.svc.ResumeAfterBoot(context.Background(), "local"); n != c.kick {
				t.Fatal(n, c.kick)
			}
			if st, aw, _, _ := e.turnByCRID("crid-boot"); st != "queued" || aw != "1" {
				t.Fatal(st, aw)
			}
		})
	}
}

func TestAStartByAnyoneClearsTheReasonAndACrashAfterItLeavesTheMessageAndTheBotAlone(t *testing.T) {
	e := newEnv(t, "")
	e.noSpawns()
	bot := e.bot("crashy", "claude")
	if _, err := e.svc.PromptStarting(context.Background(), bot.ID, waitText, "crid-c", nil, Relay{QueueClass: ports.QueueClassUser}); err != nil {
		t.Fatal(err)
	}
	e.svc.starting = map[ports.BotID]bool{}
	e.svc.NoteRunGone(context.Background(), bot.ID, "old")
	guard, err := e.svc.d.Locks.LockBot(context.Background(), bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.StartBotLockedWith(context.Background(), bot.ID, ports.StartOpts{})
	guard.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.flushed, []ports.BotID{bot.ID}) {
		t.Fatal("a start by hand schedules one flush", e.flushed)
	}
	if _, _, _, why := e.turnByCRID("crid-c"); why != "" {
		t.Fatal(why)
	}
	var line turnctl.UserQueue
	conv, err := db.EnsureConversationID(context.Background(), e.store, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.read(func(q db.CoreConn) (err error) {
		line, err = turnctl.ReadUserQueue(context.Background(), q, conv)
		return err
	}); err != nil || line.Queued != 1 || line.AwaitsStart {
		t.Fatal("with a run up it is an ordinary queued message", line, err)
	}
	started := e.started()
	e.exec("UPDATE runs SET state='exited', ended_at='2099-01-01T00:00:00.000Z' WHERE bot_id=?", bot.ID)
	e.svc.NoteRunGone(context.Background(), bot.ID, "run 已結束（pane exited）")
	if st, _, _, why := e.turnByCRID("crid-c"); st != "queued" || why != "run 已結束（pane exited）" {
		t.Fatal(st, why)
	}
	if n := e.svc.ResumeAfterBoot(context.Background(), "local"); n != 0 || e.started() != started || e.svc.InProgress(bot.ID) {
		t.Fatal(n, e.started(), started)
	}
}
