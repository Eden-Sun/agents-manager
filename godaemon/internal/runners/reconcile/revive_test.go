package reconcile

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type reviveMaint struct {
	active bool
	err    error
}

func (m *reviveMaint) HerdrMaintenanceActive(context.Context) (bool, error) { return m.active, m.err }

type reviveEnv struct {
	*passEnv
	runner   *Runner
	reviver  *AutostartReviver
	state    *fakeHostState
	maint    *reviveMaint
	shutdown context.CancelFunc
	mu       sync.Mutex
	starts   []string
	panics   bool
}

func newReviveEnv(t *testing.T) *reviveEnv {
	t.Helper()
	pe := newPassEnv(t)
	pe.exec("INSERT INTO supervisors (id, created_at, updated_at) VALUES (?, ?, ?)", supervisorinbox.SupervisorID, "2026-01-01T00:00:00.000Z", "2026-01-01T00:00:00.000Z")
	ctx, cancel := context.WithCancel(context.Background())
	re := &reviveEnv{passEnv: pe, state: newHostState(), maint: &reviveMaint{}, shutdown: cancel}
	boot := &lateBoot{}
	rev, err := NewAutostartReviver(ReviveDeps{Store: pe.store, Boot: boot, Hosts: re.state, Maintenance: re.maint, Starter: re, Locks: pe.locks, Shutdown: ctx})
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(RunnerDeps{Store: pe.store, Reconciler: pe.pass, Reviver: rev, Hosts: re.state,
		Starter: &fakeStarter{e: pe.env, fail: map[string][]error{}}, Boot: &fakeBoot{}, Startup: &fakeStartup{}})
	if err != nil {
		t.Fatal(err)
	}
	boot.r = r
	t.Cleanup(func() {
		cancel()
		rev.Wait()
		r.Close()
	})
	re.runner, re.reviver = r, rev
	return re
}

type lateBoot struct{ r *Runner }

func (b *lateBoot) AutostartStatus(host string) AutostartStatus { return b.r.AutostartStatus(host) }

func (re *reviveEnv) StartBotLocked(_ context.Context, guard ports.BotLockGuard, botID string) (string, error) {
	re.mu.Lock()
	re.starts = append(re.starts, botID)
	boom := re.panics
	re.mu.Unlock()
	if !guard.Held() || string(guard.BotID()) != botID {
		return "", fmt.Errorf("start without the bot lock")
	}
	if boom {
		panic("boom")
	}
	if re.scalar("SELECT identity FROM bots WHERE id=?", botID) == "no-such-identity" {
		return "", ports.NewLcConflict("identity_not_on_host", map[string]any{"bot_id": botID})
	}
	return re.start(botID), nil
}

func (re *reviveEnv) autostartBot(name string) string {
	b := re.bot(name, "claude", "p-local")
	re.exec("UPDATE bots SET autostart=1 WHERE id=?", b)
	return b
}

func (re *reviveEnv) start(bot string) string {
	_, p := re.herdr.workspace()
	name := agentName("local", bot)
	run := re.insertRun(bot, "running", &p, name)
	re.herdr.mu.Lock()
	re.herdr.agents = append(re.herdr.agents, agent(name, p, "idle"))
	re.herdr.mu.Unlock()
	return run
}

func (re *reviveEnv) stop(bot string) {
	re.exec("UPDATE runs SET state='stopped', exit_reason='stopped', ended_at=? WHERE bot_id=? AND state IN ('starting','running','stopping')", db.Now(), bot)
}

func (re *reviveEnv) markExited(run, why string) {
	re.exec("UPDATE runs SET state='exited', exit_reason=?, ended_at=? WHERE id=? AND state IN ('starting','running','stopping')", why, db.Now(), run)
}

func (re *reviveEnv) autostartDone(host string) {
	re.runner.mu.Lock()
	re.runner.autostart[host] = AutostartDone
	re.runner.mu.Unlock()
}

func (re *reviveEnv) herdrForgetsEverything() {
	re.herdr.mu.Lock()
	re.herdr.agents, re.herdr.panes = nil, nil
	re.herdr.mu.Unlock()
}

func (re *reviveEnv) reconcileHost() {
	re.t.Helper()
	if err := re.runner.ReconcileHost(context.Background(), "local"); err != nil {
		re.t.Fatal(err)
	}
}

func (re *reviveEnv) quiesce() {
	re.t.Helper()
	done := make(chan struct{})
	go func() {
		re.reviver.mu.Lock()
		for re.reviver.pending != 0 {
			re.reviver.idle.Wait()
		}
		re.reviver.mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		re.t.Fatal("背景補開 60 秒還沒做完（卡死）")
	}
}

func (re *reviveEnv) runs(bot string) [][2]string {
	re.t.Helper()
	var out [][2]string
	if err := re.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT state, COALESCE(exit_reason, '<nil>') FROM runs WHERE bot_id = ? ORDER BY started_at, rowid", bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r [2]string
			if err := rows.Scan(&r[0], &r[1]); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	}); err != nil {
		re.t.Fatal(err)
	}
	return out
}

func (re *reviveEnv) outcomes(bot string) []string {
	return re.strings("SELECT json_extract(payload_json, '$.outcome') FROM supervisor_inbox WHERE kind='bot_lost' AND bot_id=? ORDER BY rowid", bot)
}

func (re *reviveEnv) count(list []string, want string) int {
	n := 0
	for _, s := range list {
		if s == want {
			n++
		}
	}
	return n
}

func (re *reviveEnv) priorRestarts(bot string) {
	for attempt := range ReviveMaxRestarts {
		if _, _, err := supervisorinbox.PushInbox(context.Background(), re.store, fmt.Sprintf("bot_lost:%s:prior-%d", bot, attempt), "bot_lost", nil, &bot, nil,
			map[string]any{"outcome": "restarted"}); err != nil {
			re.t.Fatal(err)
		}
	}
}

func TestAnAutostartBotLostInAHerdrRestartIsStartedAgainAndTheSupervisorIsTold(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("auto")
	re.start(bot)
	re.autostartDone("local")
	re.herdrForgetsEverything()
	re.reconcileHost()
	re.quiesce()
	runs := re.runs(bot)
	if len(runs) != 2 || runs[0] != [2]string{"exited", "agent not found during reconcile"} || runs[1][0] != "running" {
		t.Fatalf("舊的收掉、新的起來：%v", runs)
	}
	if got := re.outcomes(bot); !reflect.DeepEqual(got, []string{"restarted"}) {
		t.Fatalf("立刻推一則 inbox：%v", got)
	}
	payload, _ := re.scalar("SELECT payload_json FROM supervisor_inbox WHERE kind='bot_lost' AND bot_id=?", bot).(string)
	for _, want := range []string{`"error":null`, `"host":"local"`, `"name":"auto"`, `"reason":"agent_not_found_during_reconcile"`, `"bot_id":"` + bot + `"`, `"lost_run_id":"`} {
		if !strings.Contains(payload, want) {
			t.Fatalf("payload lacks %s: %s", want, payload)
		}
	}
}

func TestBotsThatWereNotExpectedToRunAreLeftDown(t *testing.T) {
	re := newReviveEnv(t)
	plain := re.bot("plain", "claude", "p-local")
	stopped := re.autostartBot("stopped")
	re.start(plain)
	re.start(stopped)
	re.stop(stopped)
	re.autostartDone("local")
	re.herdrForgetsEverything()
	re.reconcileHost()
	re.quiesce()
	if re.activeRunID(plain) != "" || re.activeRunID(stopped) != "" {
		t.Fatal("沒開 autostart、使用者停掉的：不拉起來")
	}
	if len(re.outcomes(stopped)) != 0 || len(re.runs(stopped)) != 1 {
		t.Fatal("stopped bot must not be reported or restarted")
	}
}

func TestBeforeTheBootAutostartPassTheReconcileLeavesStartingToIt(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("boot")
	re.start(bot)
	re.herdrForgetsEverything()
	re.reconcileHost()
	re.quiesce()
	if re.activeRunID(bot) != "" || len(re.outcomes(bot)) != 0 {
		t.Fatal("the boot pass owns the start")
	}
	re.runner.mu.Lock()
	re.runner.autostart["local"] = AutostartInProgress
	re.runner.mu.Unlock()
	re.reviver.Revive("local", []Lost{{BotID: bot, RunID: re.runOf(bot).ID}})
	if re.activeRunID(bot) != "" || len(re.outcomes(bot)) != 0 {
		t.Fatal("an unfinished boot pass still owns the start")
	}
}

func TestAPaneTheUserClosedIsNotRevivedWhenTheEventWinsTheRace(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("closed")
	run := re.start(bot)
	re.autostartDone("local")
	re.herdrForgetsEverything()
	re.passEnv.runs.preempt = func(id string) {
		if id == run {
			re.markExited(run, "pane exited")
		}
	}
	re.reconcileHost()
	re.quiesce()
	if got := re.runs(bot); !reflect.DeepEqual(got, [][2]string{{"exited", "pane exited"}}) {
		t.Fatalf("使用者關的 pane 不能被拉起來：%v", got)
	}
	if re.activeRunID(bot) != "" || len(re.outcomes(bot)) != 0 {
		t.Fatal("不是 herdr 掉的，不推 bot_lost")
	}
}

func TestAStuckReviveDoesNotHoldUpTheReconcileCaller(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("slow")
	re.start(bot)
	re.autostartDone("local")
	re.herdrForgetsEverything()
	reached, release := make(chan struct{}), make(chan struct{})
	re.reviver.beforeStart = func(id string) {
		if id == bot {
			close(reached)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() { done <- re.runner.ReconcileHost(context.Background(), "local") }()
	<-reached
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("對帳不能等補開")
	}
	if re.reviver.Pending() != 1 || re.activeRunID(bot) != "" {
		t.Fatal("對帳回來的時候補開還沒做完、沒有新 run")
	}
	close(release)
	re.quiesce()
	if got := re.outcomes(bot); !reflect.DeepEqual(got, []string{"restarted"}) {
		t.Fatalf("補開照樣做完：%v", got)
	}
}

func TestAnUnreachableRemoteHostLosesNothingAndRevivesNothing(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.bot("far", "claude", "p-far")
	re.exec("UPDATE bots SET autostart=1 WHERE id=?", bot)
	_, p := re.herdr.workspace()
	run := re.insertRun(bot, "running", &p, "")
	re.autostartDone("far")
	if err := re.runner.ReconcileHost(context.Background(), "far"); err == nil {
		t.Fatal("連不上：整輪跳過")
	}
	re.quiesce()
	if re.activeRunID(bot) != run || len(re.runs(bot)) != 1 || len(re.outcomes(bot)) != 0 {
		t.Fatal("run 沒被收、沒有補開、沒有 inbox")
	}
}

func TestARemoteHostThatDisconnectsBeforeRevivalIsSkippedWithoutAnAttempt(t *testing.T) {
	re := newReviveEnv(t)
	re.state.mu.Lock()
	re.state.connected["far"] = true
	re.state.mu.Unlock()
	bot := re.bot("late-offline", "claude", "p-far")
	re.exec("UPDATE bots SET autostart=1 WHERE id=?", bot)
	run := re.insertRun(bot, "running", nil, "")
	re.markExited(run, LostReason)
	re.autostartDone("far")
	re.reviver.beforeStart = func(string) {
		re.state.mu.Lock()
		re.state.connected["far"] = false
		re.state.mu.Unlock()
	}
	re.reviver.Revive("far", []Lost{{BotID: bot, RunID: run}})
	if len(re.runs(bot)) != 1 || len(re.outcomes(bot)) != 0 {
		t.Fatal("offline is skipped, not counted as a failed attempt")
	}
}

func TestReviveOnlyTrustsARunWhoseRecordedExitIsTheReconcileOne(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("claimed")
	run := re.start(bot)
	re.autostartDone("local")
	re.markExited(run, "pane exited")
	re.reviver.Revive("local", []Lost{{BotID: bot, RunID: run}})
	if len(re.runs(bot)) != 1 || len(re.outcomes(bot)) != 0 {
		t.Fatal("原因是 pane exited：不拉起來")
	}
}

func TestAnAutostartRevivalDoesNotOverrideAUserStartThenStopRace(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("revive-user-stop-race")
	lost := re.start(bot)
	re.autostartDone("local")
	re.markExited(lost, LostReason)
	re.reviver.beforeStart = func(string) {
		re.start(bot)
		re.stop(bot)
	}
	re.reviver.Revive("local", []Lost{{BotID: bot, RunID: lost}})
	if len(re.runs(bot)) != 2 || re.activeRunID(bot) != "" || len(re.outcomes(bot)) != 0 {
		t.Fatal("補開不能多啟動第三個 run，使用者的 stop 保持有效")
	}
}

func TestABotThatKeepsGettingLostIsRestartedAFewTimesThenOnlyReported(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("flappy")
	re.start(bot)
	re.autostartDone("local")
	for range 5 {
		re.herdrForgetsEverything()
		re.reconcileHost()
		re.quiesce()
	}
	if runs := re.runs(bot); len(runs) != 4 {
		t.Fatalf("原本那顆＋最多 3 次重開：%v", runs)
	}
	events := re.outcomes(bot)
	if len(events) != 4 || re.count(events, "restarted") != 3 || re.count(events, "backoff") != 1 {
		t.Fatalf("每次遺失都通知：%v", events)
	}
	if re.activeRunID(bot) != "" {
		t.Fatal("退避之後留在停掉的狀態，交給 supervisor")
	}
}

func TestTheRestartLimitSurvivesADaemonRestart(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("flappy-restart")
	re.start(bot)
	re.autostartDone("local")
	re.priorRestarts(bot)
	re.herdrForgetsEverything()
	re.reconcileHost()
	re.quiesce()
	events := re.outcomes(bot)
	if re.activeRunID(bot) != "" || len(events) != ReviveMaxRestarts+1 || re.count(events, "restarted") != ReviveMaxRestarts || re.count(events, "backoff") != 1 {
		t.Fatalf("第 4 次遺失只留告警：%v", events)
	}
}

func TestABotWhosePaneTheSweepSawVanishIsRevivedToo(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("gone")
	run := re.start(bot)
	re.autostartDone("local")
	re.markExited(run, "pane gone")
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	runs := re.runs(bot)
	if len(runs) != 2 || runs[0] != [2]string{"exited", "pane gone"} || runs[1][0] != "running" {
		t.Fatalf("舊的收掉、新的起來：%v", runs)
	}
	if got := re.outcomes(bot); !reflect.DeepEqual(got, []string{"restarted"}) {
		t.Fatalf("%v", got)
	}
	if reason := re.scalar("SELECT json_extract(payload_json, '$.reason') FROM supervisor_inbox WHERE kind='bot_lost' AND bot_id=?", bot); reason != "pane_gone" {
		t.Fatalf("reason %v", reason)
	}
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	if len(re.runs(bot)) != 2 {
		t.Fatal("a second sweep must not start it again")
	}
}

func TestNothingIsRevivedOnceShutdownHasBegun(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("shutting-down")
	run := re.start(bot)
	re.autostartDone("local")
	re.markExited(run, "pane gone")
	re.shutdown()
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	if got := re.runs(bot); !reflect.DeepEqual(got, [][2]string{{"exited", "pane gone"}}) {
		t.Fatalf("關機之後不再開新的 run：%v", got)
	}
	if len(re.outcomes(bot)) != 0 || re.reviver.Pending() != 0 {
		t.Fatal("關機之後不寫 bot_lost")
	}
}

func TestAReviveInFlightIsAwaitedByGracefulShutdown(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("awaited-by-shutdown")
	run := re.start(bot)
	re.autostartDone("local")
	re.markExited(run, "pane gone")
	re.reviver.SweepLostByPaneGone()
	re.reviver.Wait()
	runs := re.runs(bot)
	if re.reviver.Pending() != 0 || len(runs) != 2 || runs[1][0] != "running" {
		t.Fatalf("wait() 回來時補開已經做完：%v", runs)
	}
	re.markExited(re.activeRunID(bot), "pane gone")
	re.reviver.SweepLostByPaneGone()
	if re.reviver.Pending() != 0 || len(re.runs(bot)) != 2 {
		t.Fatal("nothing is spawned after the wait has begun")
	}
}

func (re *reviveEnv) reviveParkedOnAHeldLock(bot string) ports.BotLockGuard {
	re.t.Helper()
	lost := re.activeRunID(bot)
	re.markExited(lost, LostReason)
	held, err := re.locks.LockBot(context.Background(), ports.BotID(bot))
	if err != nil {
		re.t.Fatal(err)
	}
	reached := make(chan struct{})
	re.reviver.beforeStart = func(string) { close(reached) }
	re.reviver.SpawnRevive("local", []Lost{{BotID: bot, RunID: lost}})
	<-reached
	return held
}

func TestAReviveThatFindsItsBotLockedWaitsForTheLockAndThenStartsIt(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("revive-bot-locked")
	re.start(bot)
	re.autostartDone("local")
	held := re.reviveParkedOnAHeldLock(bot)
	time.Sleep(20 * time.Millisecond)
	if re.activeRunID(bot) != "" {
		t.Fatal("鎖還被握著：不能開新的 run")
	}
	held.Unlock()
	re.quiesce()
	runs := re.runs(bot)
	if len(runs) != 2 || runs[0] != [2]string{"exited", LostReason} || runs[1][0] != "running" {
		t.Fatalf("鎖放開之後補開：%v", runs)
	}
	if got := re.outcomes(bot); !reflect.DeepEqual(got, []string{"restarted"}) || re.reviver.Pending() != 0 {
		t.Fatalf("決定寫進 bot_lost：%v", got)
	}
}

func TestAReviveWaitingOnABotLockGivesUpAtShutdownAndDoesNotHoldUpTheWait(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("revive-bot-locked-shutdown")
	re.start(bot)
	re.autostartDone("local")
	held := re.reviveParkedOnAHeldLock(bot)
	before := re.runs(bot)
	re.shutdown()
	waited := make(chan struct{})
	go func() {
		re.reviver.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(60 * time.Second):
		t.Fatal("關機開始後補開不能在 bot 鎖上等，否則優雅關機的 wait() 會卡住（#1429）")
	}
	held.Unlock()
	if !reflect.DeepEqual(re.runs(bot), before) || re.activeRunID(bot) != "" || len(re.outcomes(bot)) != 0 || re.reviver.Pending() != 0 {
		t.Fatal("關機中不開新的 run、不寫決定，補開的計數照常歸零")
	}
}

func TestAPaneTheUserClosedIsStillNotRevived(t *testing.T) {
	re := newReviveEnv(t)
	closed, stopped, plain, child := re.autostartBot("closed-by-user"), re.autostartBot("stopped-by-user"), re.bot("plain-gone", "claude", "p-local"), re.autostartBot("child-gone")
	all := []string{closed, stopped, plain, child}
	for _, b := range all {
		re.start(b)
	}
	re.exec("UPDATE bots SET managed_by='child' WHERE id=?", child)
	re.autostartDone("local")
	for b, why := range map[string]string{closed: "pane exited", plain: "pane gone", child: "pane gone"} {
		re.markExited(re.activeRunID(b), why)
	}
	re.stop(stopped)
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	for _, b := range all {
		if len(re.runs(b)) != 1 || re.activeRunID(b) != "" || len(re.outcomes(b)) != 0 {
			t.Fatalf("%s：不補開", b)
		}
	}
}

func TestALostRunThatCouldNotBeRestartedIsDecidedOnceNotEverySweep(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("no-identity")
	run := re.start(bot)
	re.autostartDone("local")
	re.markExited(run, "pane gone")
	re.exec("UPDATE bots SET identity='no-such-identity' WHERE id=?", bot)
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	if got := re.outcomes(bot); !reflect.DeepEqual(got, []string{"failed"}) || len(re.runs(bot)) != 1 {
		t.Fatalf("%v", got)
	}
	if e, _ := re.scalar("SELECT json_extract(payload_json, '$.error') FROM supervisor_inbox WHERE kind='bot_lost' AND bot_id=?", bot).(string); !strings.Contains(e, "identity_not_on_host") {
		t.Fatalf("the failure is recorded: %q", e)
	}
	re.exec("UPDATE bots SET identity=NULL WHERE id=?", bot)
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	if len(re.runs(bot)) != 1 || len(re.outcomes(bot)) != 1 {
		t.Fatal("已經決定過的 lost run 不再補開")
	}
}

func TestABackoffDecisionForALostRunIsNotReversedWhenTheWindowSlides(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("backoff-slides")
	run := re.start(bot)
	re.autostartDone("local")
	re.priorRestarts(bot)
	re.markExited(run, "pane gone")
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	if re.activeRunID(bot) != "" {
		t.Fatal("第一輪：額度用完，不再開")
	}
	re.exec("UPDATE supervisor_inbox SET created_at = '2020-01-01T00:00:00.000Z' WHERE event_key LIKE ?", "bot_lost:"+bot+":prior-%")
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	if re.activeRunID(bot) != "" || len(re.runs(bot)) != 1 {
		t.Fatal("backoff 的決定不能因為窗口滑動就翻案")
	}
}

func TestPaneGoneRevivalRespectsTheBackoffWindow(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("gone-flappy")
	run := re.start(bot)
	re.autostartDone("local")
	re.priorRestarts(bot)
	re.markExited(run, "pane gone")
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	events := re.outcomes(bot)
	if re.activeRunID(bot) != "" || len(re.runs(bot)) != 1 || re.count(events, "backoff") != 1 || re.count(events, "restarted") != ReviveMaxRestarts {
		t.Fatalf("退避額度用完：不再開：%v", events)
	}
}

func TestAHandedOffPaneGoneBotIsNotRevivedOrReported(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("handed-off-lost")
	run := re.start(bot)
	re.autostartDone("local")
	re.exec("UPDATE projects SET handed_off_to='mac' WHERE id='p-local'")
	re.markExited(run, "pane gone")
	re.reviver.SweepLostByPaneGone()
	re.quiesce()
	re.reviver.Revive("local", []Lost{{BotID: bot, RunID: run}})
	if got := re.runs(bot); !reflect.DeepEqual(got, [][2]string{{"exited", "pane gone"}}) || len(re.outcomes(bot)) != 0 {
		t.Fatalf("移交專案不寫 bot_lost，也不消耗重開退避額度：%v", got)
	}
}

func TestReviveLeavesLostBotsAloneDuringHerdrMaintenanceOrWhenItCannotBeRead(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("maintenance")
	run := re.start(bot)
	re.autostartDone("local")
	re.markExited(run, LostReason)
	lost := []Lost{{BotID: bot, RunID: run}}
	re.maint.active = true
	re.reviver.Revive("local", lost)
	re.maint.active, re.maint.err = false, errInjected
	re.reviver.Revive("local", lost)
	if len(re.runs(bot)) != 1 || len(re.outcomes(bot)) != 0 {
		t.Fatal("maintenance owns the bots; an unreadable state fails closed")
	}
	re.maint.err = nil
	re.reviver.Revive("local", lost)
	if got := re.outcomes(bot); !reflect.DeepEqual(got, []string{"restarted"}) {
		t.Fatalf("%v", got)
	}
}

func TestAPanickingRevivalStartIsRecordedAsFailedAndReleasesTheBotLock(t *testing.T) {
	re := newReviveEnv(t)
	bot := re.autostartBot("panics")
	run := re.start(bot)
	re.autostartDone("local")
	re.markExited(run, LostReason)
	re.panics = true
	re.reviver.Revive("local", []Lost{{BotID: bot, RunID: run}})
	if got := re.outcomes(bot); !reflect.DeepEqual(got, []string{"failed"}) {
		t.Fatalf("%v", got)
	}
	guard, ok := re.locks.TryLockBot(ports.BotID(bot))
	if !ok {
		t.Fatal("the bot lock leaked")
	}
	guard.Unlock()
}

func TestAZeroOrIncompleteReviverFailsClosed(t *testing.T) {
	re := newReviveEnv(t)
	full := re.reviver.deps
	for name, strip := range map[string]func(*ReviveDeps){
		"store": func(d *ReviveDeps) { d.Store = nil }, "boot": func(d *ReviveDeps) { d.Boot = nil }, "hosts": func(d *ReviveDeps) { d.Hosts = nil },
		"maintenance": func(d *ReviveDeps) { d.Maintenance = nil }, "starter": func(d *ReviveDeps) { d.Starter = nil },
		"locks": func(d *ReviveDeps) { d.Locks = nil }, "shutdown": func(d *ReviveDeps) { d.Shutdown = nil },
	} {
		d := full
		strip(&d)
		if r, err := NewAutostartReviver(d); err != ErrNotReady || r != nil {
			t.Fatalf("missing %s must fail closed", name)
		}
	}
	var zero *AutostartReviver
	zero.SpawnRevive("local", []Lost{{BotID: "b", RunID: "r"}})
	zero.Revive("local", []Lost{{BotID: "b", RunID: "r"}})
	zero.SweepLostByPaneGone()
	zero.RunPaneGoneSweeper(context.Background())
	zero.Wait()
	empty := &AutostartReviver{}
	empty.SpawnRevive("local", []Lost{{BotID: "b", RunID: "r"}})
	empty.Revive("local", []Lost{{BotID: "b", RunID: "r"}})
	empty.SweepLostByPaneGone()
	empty.Wait()
	if zero.Pending() != 0 || empty.Pending() != 0 {
		t.Fatal("a zero reviver does nothing")
	}
}

func TestAutostartReviveMatchesTheRustSourcesVerbatim(t *testing.T) {
	core := readRustSource(t, "../../../../daemon/src/autostart_revive.rs")
	runner := readRustSource(t, "../../../../daemon/src/runners/autostart_revive.rs")
	for name, c := range map[string][2]string{
		"sqlReviveSlots": {core, sqlReviveSlots}, "sqlReviveLastRun": {core, sqlReviveLastRun},
		"sqlReviveDecided": {runner, sqlReviveDecided}, "sqlReviveExitWhy": {runner, sqlReviveExitWhy}, "sqlPaneGoneLostBot": {runner, sqlPaneGoneLostBot},
	} {
		if !strings.Contains(c[0], `"`+collapseSpace(c[1])+`"`) {
			t.Errorf("%s is not verbatim in the Rust source: %s", name, c[1])
		}
	}
	for _, s := range []string{
		`pub(crate) const LOST_REASON: &str = "` + LostReason + `";`,
		`pub(crate) const PANE_GONE_REASON: &str = "` + PaneGoneReason + `";`,
		`pub(crate) const MAX_RESTARTS: usize = 3;`,
		`pub(crate) const WINDOW: Duration = Duration::from_secs(30 * 60);`,
		`exit_reason.chars().map(|c| if c.is_ascii_alphanumeric() { c } else { '_' }).collect()`,
		`bot.deleted_at.is_some() || bot.autostart != 1 || bot.managed_by == "child"`,
	} {
		if !strings.Contains(core, collapseSpace(s)) {
			t.Errorf("autostart_revive.rs drifted: %s", s)
		}
	}
	for _, s := range []string{
		`const PANE_GONE_LOOKBACK_SECS: i64 = 30 * 60;`,
		`const PANE_GONE_SWEEP_EVERY: std::time::Duration = std::time::Duration::from_secs(30);`,
		`format!("bot_lost:{}:{}", bot.id, l.run_id)`,
		`"bot_id": bot.id, "name": bot.name, "host": host, "lost_run_id": l.run_id,`,
		`"outcome": outcome, "error": error,`,
		`("backoff", None)`, `("restarted", None)`, `("failed", Some(format!("{e:?}")))`,
		`"bot_lost", None, Some(&bot.id), None, &payload`,
	} {
		if !strings.Contains(runner, collapseSpace(s)) {
			t.Errorf("runners/autostart_revive.rs drifted: %s", s)
		}
	}
	if ReviveMaxRestarts != 3 || reviveWindowSecs != 1800 || paneGoneLookbackSecs != 1800 || paneGoneSweepEvery != 30*time.Second {
		t.Error("revive constants drifted")
	}
	if got := ReasonSlug("agent not found during reconcile"); got != "agent_not_found_during_reconcile" {
		t.Errorf("slug %q", got)
	}
	if got := ReasonSlug("páne-gone 9"); got != "p_ne_gone_9" {
		t.Errorf("non-ASCII slug %q", got)
	}
}
