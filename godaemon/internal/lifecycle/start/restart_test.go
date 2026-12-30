package start

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) botWithRun(managedBy, kind, status string) (db.Bot, string) {
	e.t.Helper()
	bot := e.bot("busy-"+db.NewULID()[20:], kind)
	e.exec("UPDATE bots SET managed_by=?, auto_approve=1 WHERE id=?", managedBy, bot.ID)
	runID := db.NewULID()
	pane := "pane-" + runID[20:]
	agent := "proj-" + strings.ToLower(bot.Name)
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, tab_id, pane_id, agent_name, herdr_session, adopted, started_at) VALUES (?,?,'running',?,'ws-old',?,?,?,'test',1,?)",
		runID, bot.ID, status, "tab-"+pane, pane, agent, db.Now())
	e.sw.herdr.occupy(agent, pane, "term-"+pane, kind, "")
	b, _ := fetchBot(context.Background(), e.svc, bot.ID)
	return *b, runID
}

func (e *env) runState(run string) string {
	e.t.Helper()
	return e.values("SELECT state FROM runs WHERE id=?", run)[0]
}

func reasonBusy(t *testing.T, err error) (string, string) {
	t.Helper()
	if lcKind(err) != ports.LcConflict {
		t.Fatalf("expected 409, got %v", err)
	}
	b := lcBody(err)
	r, _ := b["reason"].(string)
	busy, _ := b["busy"].(string)
	return r, busy
}

func noInterrupt(t *testing.T, e *env) {
	t.Helper()
	for _, m := range e.sw.herdr.methods() {
		if m == "agent.send_keys" || m == "pane.close" || m == "agent.start" {
			t.Fatalf("什麼都不該動：%v", e.sw.herdr.methods())
		}
	}
}

func TestARestartThatCannotStartAgainIsNotRecordedAsAUserStop(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	e.exec("UPDATE bots SET identity='nope-not-on-this-host', autostart=1 WHERE id=?", bot.ID)
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, nil)
	if lcKind(err) != ports.LcConflict {
		t.Fatal(err)
	}
	if got := e.runState(run); got != "exited" {
		t.Fatalf("重啟沒開回來，不是使用者停的：%s", got)
	}
	if e.activeRun(bot.ID) != nil {
		t.Fatal("no active run expected")
	}
	if e.seen("revoke_orphaned:"+bot.ID) != 1 {
		t.Fatal("沒開回來要收掉孤兒佇列")
	}
	if !slices.Contains(mapsValues(e.rw.intents), "fail") {
		t.Fatalf("intent: %v", e.rw.intents)
	}
}

func mapsValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func TestARestartThatCannotRelabelItsOldRunSaysSoAndRetries(t *testing.T) {
	e := newEnv(t, refuseRunState("exited"))
	bot, run := e.botWithRun("user", "claude", "idle")
	e.exec("UPDATE bots SET identity='nope-not-on-this-host', autostart=1 WHERE id=?", bot.ID)
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, nil)
	b := lcBody(err)
	if lcKind(err) != ports.LcUncommitted || b["error"] != "restart_state_uncommitted" || b["run_id"] != run {
		t.Fatalf("舊 run 還記著使用者要它停，不能只回 start 的錯：%v", err)
	}
	if s, _ := b["start_error"].(string); !strings.Contains(s, "nope-not-on-this-host") {
		t.Fatalf("start 的錯一起帶回：%v", b)
	}
	if got := e.runState(run); got != "stopped" {
		t.Fatal(got)
	}
	if !slices.Contains(e.settles, run+":"+string(runstate.SettleRelabel)) {
		t.Fatalf("排了改標的重試：%v", e.settles)
	}
	if !slices.Contains(mapsValues(e.rw.intents), "fail") {
		t.Fatalf("intent: %v", e.rw.intents)
	}
}

func TestABotThatGotBusyBeforeTheLockIsNotRestarted(t *testing.T) {
	e := newEnv(t, "")
	opts := ports.StartOpts{ResumeNative: true, RequireIdle: true}
	for _, status := range []string{"working", "blocked"} {
		bot, run := e.botWithRun("user", "claude", status)
		_, err := e.svc.RestartBot(context.Background(), bot.ID, opts, nil)
		if r, busy := reasonBusy(t, err); r != "not_idle" || busy != status {
			t.Fatal(r, busy)
		}
		if r := e.activeRun(bot.ID); r == nil || r.ID != run || r.State != "running" {
			t.Fatal(r)
		}
	}
	bot, run := e.botWithRun("user", "claude", "idle")
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,?,?,'web','in_flight','ok',?)", db.NewULID(), e.conv(bot.ID), run, db.Now())
	if _, busy := reasonBusy(t, func() error { _, err := e.svc.RestartBot(context.Background(), bot.ID, opts, nil); return err }()); busy != "turn_in_flight" {
		t.Fatal(busy)
	}
	kid, _ := e.botWithRun("child", "claude", "working")
	_, err := e.svc.RestartChildInPaneWith(context.Background(), kid.ID, true)
	if _, busy := reasonBusy(t, err); busy != "working" {
		t.Fatal(busy)
	}
	noInterrupt(t, e)
	if len(e.rw.intents) != 0 {
		t.Fatalf("idle 檢查在 intent 之前：%v", e.rw.intents)
	}
}

func TestABotWithAQueuedPromptIsNotRestartedWhenAskedToRefuse(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES (?,?,'web','queued','pending',?)", db.NewULID(), e.conv(bot.ID), db.Now())
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{RequireIdle: true, RequireNoQueued: true}, nil)
	if r, busy := reasonBusy(t, err); r != "not_idle" || busy != "turn_queued" {
		t.Fatal(r, busy)
	}
	if r := e.activeRun(bot.ID); r == nil || r.ID != run || r.State != "running" {
		t.Fatal(r)
	}
	noInterrupt(t, e)
}

func TestABotWithBackgroundJobsIsNotRestartedWhenAskedToRefuse(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	e.rw.jobs[run] = 2
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true, RequireIdle: true, RefuseBackgroundJobs: true}, nil)
	if _, busy := reasonBusy(t, err); busy != "background_jobs:2" {
		t.Fatal(busy)
	}
	noInterrupt(t, e)
}

func TestAChildThatStartsWorkingRightBeforeTheInPaneRestartIsNotInterrupted(t *testing.T) {
	e := newEnv(t, "")
	kid, run := e.botWithRun("child", "claude", "idle")
	e.rw.beforeGrace = func() { e.exec("UPDATE runs SET agent_status='working' WHERE id=?", run) }
	_, err := e.svc.RestartChildInPaneWith(context.Background(), kid.ID, true)
	if r, _ := reasonBusy(t, err); r != "not_idle" {
		t.Fatal(r)
	}
	if r := e.activeRun(kid.ID); r == nil || r.ID != run || r.State != "running" {
		t.Fatal(r)
	}
	noInterrupt(t, e)
}

func TestAChildBackgroundHookReportBeforeStoppingBlocksTheInPaneRestart(t *testing.T) {
	e := newEnv(t, "")
	kid, run := e.botWithRun("child", "claude", "idle")
	e.rw.beforeGrace = func() { e.rw.jobs[run] = 1 }
	_, err := e.svc.RestartChildInPaneWith(context.Background(), kid.ID, true)
	if _, busy := reasonBusy(t, err); busy != "background_jobs" || lcBody(err)["background_jobs"] != uint32(1) {
		t.Fatal(err)
	}
	if r := e.activeRun(kid.ID); r == nil || r.ID != run || r.State != "running" {
		t.Fatal(r)
	}
	noInterrupt(t, e)
}

func TestABotThatStartsWorkingRightBeforeTheRestartStopIsNotInterrupted(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	e.rw.beforeStop = func() { e.exec("UPDATE runs SET agent_status='working' WHERE id=?", run) }
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{ResumeNative: true, RequireIdle: true}, nil)
	if r, busy := reasonBusy(t, err); r != "not_idle" || busy != "working" {
		t.Fatal(r, busy)
	}
	if r := e.activeRun(bot.ID); r == nil || r.ID != run || r.State != "running" {
		t.Fatal(r)
	}
	noInterrupt(t, e)
	if !slices.Contains(mapsValues(e.rw.intents), "abandon") {
		t.Fatalf("什麼都沒停：intent 放棄，不是失敗：%v", e.rw.intents)
	}
}

func TestARestartStopsAndStartsAgainAndFlushesTheQueue(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	got, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == run || e.runState(run) != "stopped" || e.runState(got) != "running" {
		t.Fatal(got, e.runState(run))
	}
	if !slices.Contains(e.flushed, bot.ID) || e.seen("hold:"+bot.ID) != 1 || e.seen("unhold:"+bot.ID) != 1 {
		t.Fatal(e.flushed, e.events)
	}
	if !slices.Contains(mapsValues(e.rw.intents), "complete") {
		t.Fatal(e.rw.intents)
	}
}

func TestAnAPIBotRestartIsRefused(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("api", "claude-api")
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, nil)
	if r, _ := reasonBusy(t, err); r != "api_bot_restart_unsupported" {
		t.Fatal(r)
	}
}

func TestAChildIsNeverRestartedWithStopAndStart(t *testing.T) {
	e := newEnv(t, "")
	kid, run := e.botWithRun("child", "claude", "idle")
	_, err := e.svc.RestartBot(context.Background(), kid.ID, ports.StartOpts{}, nil)
	if r, _ := reasonBusy(t, err); r != "child_restarts_in_pane" {
		t.Fatal(r)
	}
	if msg, _ := lcBody(err)["message"].(string); !strings.Contains(msg, "herdr") || strings.Contains(msg, "restart_child_in_pane") {
		t.Fatalf("the refusal must name what the caller can do, not an internal function nobody can reach: %q", msg)
	}
	if e.runState(run) != "running" {
		t.Fatal("untouched")
	}
}

func TestAnExpectedRestartRunThatChangedIsRefused(t *testing.T) {
	e := newEnv(t, "")
	bot, _ := e.botWithRun("user", "claude", "idle")
	other := "someone-else"
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{ExpectedRestartRun: &other}, nil)
	if r, _ := reasonBusy(t, err); r != "restart_run_changed" {
		t.Fatal(r)
	}
	noInterrupt(t, e)
}

func TestAnExpectedRestartRunWithoutASessionCannotResume(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{ExpectedRestartRun: &run}, nil)
	if lcBody(err)["reason"] != "cannot_resume" && !strings.Contains(err.Error(), "no_session_id") {
		t.Fatal(err)
	}
	noInterrupt(t, e)
}

func TestARestartWithAStaleHostFenceIsRefusedBeforeAnything(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, &ports.HostFence{HostID: "mac", Generation: 1})
	if err == nil || e.runState(run) != "running" {
		t.Fatal(err)
	}
	noInterrupt(t, e)
}

func TestARestartPastADeadPaneEndsItAndStartsAgain(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	got, err := e.svc.RestartStart(context.Background(), bot.ID, ports.StartOpts{}, nil)
	if err != nil || got == run || e.runState(run) != "exited" || e.seen("exited:"+run) != 1 {
		t.Fatal(err, e.runState(run))
	}
}

func TestARestartBlockedByALiveRunReturnsTheConflict(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	e.rw.alive = true
	_, err := e.svc.RestartStart(context.Background(), bot.ID, ports.StartOpts{}, nil)
	if r, _ := reasonBusy(t, err); r != "active run already exists" || e.runState(run) != "running" {
		t.Fatal(r)
	}
}

func TestResumeRestartLockedFinishesAStoppingRunAndStartsAgain(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	e.exec("UPDATE runs SET state='stopping' WHERE id=?", run)
	ctx := context.Background()
	guard, _ := e.svc.d.Locks.LockBot(ctx, bot.ID)
	err := e.svc.ResumeRestartLocked(ctx, bot.ID, ports.StartOpts{RequireIdle: true}, &run)
	guard.Unlock()
	got := e.activeRun(bot.ID).ID
	if err != nil || got == run {
		t.Fatal(err)
	}
	if e.runState(run) != "exited" || e.runState(got) != "running" || e.seen("stop_for_restart") != 1 || !slices.Contains(e.flushed, bot.ID) {
		t.Fatal(e.runState(run), e.events)
	}
}

func TestResumeCredentialRotationLockedRestartsFromTheRecordedRun(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	ctx := context.Background()
	guard, _ := e.svc.d.Locks.LockBot(ctx, bot.ID)
	err := e.svc.ResumeCredentialRotationLocked(ctx, bot.ID, ports.StartOpts{}, run)
	guard.Unlock()
	got := e.activeRun(bot.ID).ID
	if err != nil || got == run || e.runState(run) != "stopped" || e.runState(got) != "running" {
		t.Fatal(err)
	}
}

func TestARestartWhoseNewRunCannotBeRecordedRunningStillFlushesTheQueueOnceItSettles(t *testing.T) {
	e := newEnv(t, refuseRunState("running"))
	bot, run := e.botWithRun("user", "claude", "idle")
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, nil)
	b := lcBody(err)
	if lcKind(err) != ports.LcUncommitted || b["error"] != "start_state_uncommitted" {
		t.Fatal(err)
	}
	newRun, _ := b["run_id"].(string)
	if newRun == "" || newRun == run || !e.svc.WatchingForRunning(newRun) {
		t.Fatal(b)
	}
	if e.runState(run) != "stopped" || e.seen("revoke_orphaned:"+bot.ID) != 0 {
		t.Fatal("agent 起來了：舊 run 不改標、佇列不撤")
	}
	if !slices.Contains(mapsValues(e.rw.intents), "complete") {
		t.Fatal(e.rw.intents)
	}
}

type reconcileRestartLifecycle interface {
	ResumeRestartLocked(ctx context.Context, botID string, opts ports.StartOpts, fromRun *string) error
	ResumeCredentialRotationLocked(ctx context.Context, botID string, opts ports.StartOpts, runID string) error
	RestartBot(ctx context.Context, botID string, opts ports.StartOpts, fence *ports.HostFence) (string, error)
	StartBotWith(ctx context.Context, botID string, opts ports.StartOpts) (string, error)
	StartBot(ctx context.Context, botID string) (string, error)
}

var _ reconcileRestartLifecycle = (*Service)(nil)

func TestARestartWhoseHostIsReplacedDuringTheStopDoesNotStartAgain(t *testing.T) {
	e := newEnv(t, "")
	bot, run := e.botWithRun("user", "claude", "idle")
	e.rw.hostGen = 1
	e.rw.beforeStop = func() { e.rw.hostGen = 2 }
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, &ports.HostFence{HostID: "local", Generation: 1})
	if lcBody(err)["reason"] != "host_superseded" {
		t.Fatal(err)
	}
	if e.runState(run) != "stopped" || e.activeRun(bot.ID) != nil {
		t.Fatal(e.runState(run), e.activeRun(bot.ID))
	}
	if slices.Contains(e.sw.herdr.methods(), "agent.start") || slices.Contains(e.sw.herdr.methods(), "pane.split") {
		t.Fatal(e.sw.herdr.methods())
	}
}

func TestAWatchForRunningIsForgottenOnceItEnds(t *testing.T) {
	e := newEnv(t, "")
	e.autoClock()
	bot, run := e.botWithRun("user", "claude", "idle")
	done := make(chan struct{})
	e.svc.spawn = func(ctx context.Context, _ string, fn func(context.Context)) {
		go func() {
			defer close(done)
			fn(ctx)
		}()
	}
	e.svc.FlushOnceRunning(context.Background(), bot.ID, run)
	<-done
	if e.svc.WatchingForRunning(run) {
		t.Fatal("a finished watch must not stay in the list")
	}
}

func TestRestartRefusesBeforeStoppingWhenMuseModelPlanBlocked(t *testing.T) {
	e := newEnv(t, "")
	e.svc.d.PlanFor = func(host, kind string, identity *string) (string, bool) {
		return "Muse Code Everyday Usage", true
	}
	bot, run := e.botWithRun("user", "muse", "idle")
	e.exec("UPDATE bots SET model='muse-wonder-1.0' WHERE id=?", bot.ID)
	_, err := e.svc.RestartBot(context.Background(), bot.ID, ports.StartOpts{}, nil)
	if lcKind(err) != ports.LcBad || !strings.Contains(err.Error(), "muse-wonder-1.0") || !strings.Contains(err.Error(), "muse-ember-1.1") {
		t.Fatalf("plan-blocked restart must refuse naming plan, model and the usable one: %v", err)
	}
	if got := e.runState(run); got != "running" {
		t.Fatalf("preflight refusal must leave the run untouched: %s", got)
	}
	noInterrupt(t, e)
}
