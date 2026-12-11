package autorevive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-local', '/tmp', 'local', 'local', '2026-01-01T00:00:00.000Z');
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-far', '/x', 'far', 'far', '2026-01-01T00:00:00.000Z');
`

type statusMap struct {
	mu   sync.Mutex
	done map[string]bool
}

func (s *statusMap) set(host string, done bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done[host] = done
}

func (s *statusMap) AutostartStatus(host string) reconcile.AutostartStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done[host] {
		return reconcile.AutostartDone
	}
	return reconcile.AutostartNotRun
}

type fx struct {
	t        *testing.T
	store    *db.CoreStore
	bg       *appstate.Background
	locks    *appstate.BotLocks
	status   *statusMap
	r        *Reviver
	n        atomic.Int64
	offline  sync.Map
	maint    atomic.Bool
	maintErr atomic.Pointer[error]

	mu        sync.Mutex
	startErr  error
	startHook func(botID string)
	unheld    int
}

func newFx(t *testing.T) *fx {
	t.Helper()
	t.Parallel()
	store, _ := testdb.ShadowStore(t, seed)
	f := &fx{t: t, store: store, bg: appstate.NewBackground(), locks: appstate.NewBotLocks(), status: &statusMap{done: map[string]bool{"local": true, "far": true}}}
	t.Cleanup(func() {
		f.bg.Stop()
		f.bg.WaitFor(10 * time.Second)
	})
	r, err := New(Deps{
		Store:     store,
		Tasks:     f.bg,
		Locks:     f.locks,
		Starter:   f,
		Autostart: f.status,
		MaintenanceActive: func(context.Context) (bool, error) {
			if e := f.maintErr.Load(); e != nil {
				return false, *e
			}
			return f.maint.Load(), nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		HostConnected: func(_ context.Context, host string) bool {
			_, off := f.offline.Load(host)
			return !off
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.r = r
	return f
}

func (f *fx) StartBotLockedWith(_ context.Context, guard ports.BotLockGuard, _ ports.StartOpts) (ports.RunID, error) {
	f.mu.Lock()
	hook, startErr := f.startHook, f.startErr
	if guard == nil || !guard.Held() {
		f.unheld++
	}
	f.mu.Unlock()
	if hook != nil {
		hook(string(guard.BotID()))
	}
	if startErr != nil {
		return "", startErr
	}
	return ports.RunID(f.run(string(guard.BotID()), "running", nil)), nil
}

func (f *fx) exec(stmt string, args ...any) {
	f.t.Helper()
	if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), stmt, args...)
		return err
	}); err != nil {
		f.t.Fatalf("%s: %v", stmt, err)
	}
}

func (f *fx) bot(name, project string, autostart int) string {
	f.t.Helper()
	id := "b-" + name
	f.exec("INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at, position) VALUES (?,?,?,?,'[]',?,1,'tok',?,?)",
		id, project, name, "claude", autostart, db.Now(), f.n.Add(1))
	return id
}

func (f *fx) autostartBot(name string) string { return f.bot(name, "p-local", 1) }

func (f *fx) run(botID, state string, why *string) string {
	f.t.Helper()
	n := f.n.Add(1)
	id := fmt.Sprintf("r-%s-%d", botID, n)
	started := fmt.Sprintf("2026-01-01T00:00:%02d.%03dZ", n/1000%60, n%1000)
	var ended any
	if state == "exited" {
		ended = db.Now()
	}
	f.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, ended_at, exit_reason) VALUES (?,?,?,?,?,?,?)", id, botID, state, "idle", started, ended, why)
	return id
}

func (f *fx) exitRun(runID, why string) {
	f.exec("UPDATE runs SET state='exited', exit_reason=?, ended_at=? WHERE id=?", why, db.Now(), runID)
}

func (f *fx) lostRun(botID, why string) reconcile.Lost {
	return reconcile.Lost{BotID: botID, RunID: f.run(botID, "exited", &why)}
}

type runRow struct {
	state string
	why   string
}

func (f *fx) runs(botID string) []runRow {
	f.t.Helper()
	var out []runRow
	if err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT state, COALESCE(exit_reason,'') FROM runs WHERE bot_id=? ORDER BY started_at, rowid", botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r runRow
			if err := rows.Scan(&r.state, &r.why); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	}); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fx) active(botID string) bool {
	f.t.Helper()
	var run *db.Run
	if err := f.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(context.Background(), q, botID)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return run != nil
}

type lostEvent struct {
	outcome, reason, lostRun, err string
}

func (f *fx) events(botID string) []lostEvent {
	f.t.Helper()
	var out []lostEvent
	if err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), `SELECT COALESCE(json_extract(payload_json,'$.outcome'),''), COALESCE(json_extract(payload_json,'$.reason'),''),
			COALESCE(json_extract(payload_json,'$.lost_run_id'),''), COALESCE(json_extract(payload_json,'$.error'),'')
			FROM supervisor_inbox WHERE kind='bot_lost' AND bot_id=? ORDER BY rowid`, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e lostEvent
			if err := rows.Scan(&e.outcome, &e.reason, &e.lostRun, &e.err); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	}); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func count(evs []lostEvent, outcome string) int {
	n := 0
	for _, e := range evs {
		if e.outcome == outcome {
			n++
		}
	}
	return n
}

func (f *fx) priorRestarts(botID string) { f.priorOutcomes(botID, "restarted") }

func (f *fx) priorOutcomes(botID, outcome string) {
	f.t.Helper()
	for i := range MaxRestarts {
		id := botID
		if err := f.store.Write(context.Background(), func(q db.CoreConn) error {
			_, _, err := supervisorinbox.PushInboxTx(context.Background(), q, fmt.Sprintf("bot_lost:%s:prior-%d", botID, i), "bot_lost", nil, &id, nil, map[string]any{"outcome": outcome})
			return err
		}); err != nil {
			f.t.Fatal(err)
		}
	}
}

type lostReconciler struct {
	reconcile.HostState
	reconcile.BotStarter
	reconcile.BootRecovery
	reconcile.StartupRecovery
	f   *fx
	err error
}

func (s *lostReconciler) ReconcileLocked(ctx context.Context, host string) ([]reconcile.Lost, error) {
	if s.err != nil {
		return nil, s.err
	}
	var lost []reconcile.Lost
	var active []db.Run
	if err := s.f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT r.id, r.bot_id FROM runs r JOIN bots b ON b.id=r.bot_id JOIN projects p ON p.id=b.project_id
			WHERE p.host=? AND r.state IN ('starting','running') ORDER BY r.rowid`, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r db.Run
			if err := rows.Scan(&r.ID, &r.BotID); err != nil {
				return err
			}
			active = append(active, r)
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	for _, r := range active {
		s.f.exitRun(r.ID, LostReason)
		lost = append(lost, reconcile.Lost{BotID: r.BotID, RunID: r.ID})
	}
	return lost, nil
}

func (s *lostReconciler) ReconcileWithoutSweep(ctx context.Context, host string) ([]reconcile.Lost, error) {
	return s.ReconcileLocked(ctx, host)
}

func (f *fx) reconciler(err error) *reconcile.Runner {
	f.t.Helper()
	stub := &lostReconciler{f: f, err: err}
	r, err2 := reconcile.NewRunner(reconcile.RunnerDeps{Store: f.store, Reconciler: stub, Reviver: f.r, Hosts: stub, Starter: stub, Boot: stub, Startup: stub})
	if err2 != nil {
		f.t.Fatal(err2)
	}
	f.t.Cleanup(r.Close)
	return r
}

func (f *fx) gate(botID string) (reached chan struct{}, release chan struct{}) {
	reached, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.r.d.BeforeStart = func(_ context.Context, id string) {
		if id != botID {
			return
		}
		once.Do(func() {
			close(reached)
			<-release
		})
	}
	return reached, release
}

func TestAnAutostartBotLostInAHerdrRestartIsStartedAgainAndTheSupervisorIsTold(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("auto")
	f.run(bot, "running", nil)
	if err := f.reconciler(nil).ReconcileHost(context.Background(), "local"); err != nil {
		t.Fatal(err)
	}
	f.r.Quiesce()
	runs := f.runs(bot)
	if len(runs) != 2 || runs[0] != (runRow{"exited", LostReason}) || runs[1].state != "running" {
		t.Fatalf("舊的收掉、新的起來：%v", runs)
	}
	ev := f.events(bot)
	if len(ev) != 1 || ev[0].outcome != "restarted" || ev[0].reason != "agent_not_found_during_reconcile" {
		t.Fatalf("立刻推一則 inbox：%v", ev)
	}
	if f.unheld != 0 {
		t.Fatal("start must receive the held bot lock")
	}
}

func TestBotsThatWereNotExpectedToRunAreLeftDown(t *testing.T) {
	f := newFx(t)
	plain := f.bot("plain", "p-local", 0)
	stopped := f.autostartBot("stopped")
	child := f.autostartBot("child")
	f.exec("UPDATE bots SET managed_by='child' WHERE id=?", child)
	a := f.lostRun(plain, LostReason)
	b := f.lostRun(stopped, "stopped")
	c := f.lostRun(child, LostReason)
	f.r.Revive(context.Background(), "local", []reconcile.Lost{a, b, c})
	if len(f.runs(child)) != 1 || len(f.events(child)) != 0 {
		t.Fatal("child 由 parent 管：不補開")
	}
	if f.active(plain) || f.active(stopped) {
		t.Fatal("沒開 autostart、使用者停掉的：不拉起來")
	}
	if len(f.events(stopped)) != 0 || len(f.events(plain)) != 0 || len(f.runs(stopped)) != 1 {
		t.Fatal("no bot_lost, no new run")
	}
}

func TestBeforeTheBootAutostartPassTheReconcileLeavesStartingToIt(t *testing.T) {
	f := newFx(t)
	f.status.set("local", false)
	bot := f.autostartBot("boot")
	f.run(bot, "running", nil)
	if err := f.reconciler(nil).ReconcileHost(context.Background(), "local"); err != nil {
		t.Fatal(err)
	}
	f.r.Quiesce()
	if f.active(bot) || len(f.events(bot)) != 0 {
		t.Fatal("開機那一輪還沒跑完：不補開、不通知")
	}
}

func TestAPaneTheUserClosedIsNotRevivedWhenTheEventWinsTheRace(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("closed")
	run := f.run(bot, "running", nil)
	lost := reconcile.Lost{BotID: bot, RunID: run}
	f.exitRun(run, "pane exited")
	f.r.SpawnRevive("local", []reconcile.Lost{lost})
	f.r.Quiesce()
	if runs := f.runs(bot); len(runs) != 1 || runs[0] != (runRow{"exited", "pane exited"}) {
		t.Fatalf("使用者關的 pane 不能被拉起來：%v", runs)
	}
	if len(f.events(bot)) != 0 {
		t.Fatal("不是 herdr 掉的，不推 bot_lost")
	}
}

func TestAStuckReviveDoesNotHoldUpTheReconcileCaller(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("slow")
	f.run(bot, "running", nil)
	reached, release := f.gate(bot)
	done := make(chan error, 1)
	go func() { done <- f.reconciler(nil).ReconcileHost(context.Background(), "local") }()
	<-reached
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.r.Pending() != 1 {
		t.Fatalf("對帳回來的時候補開還沒做完：pending %d", f.r.Pending())
	}
	if f.active(bot) {
		t.Fatal("補開卡在閘門：沒有新 run")
	}
	close(release)
	f.r.Quiesce()
	if ev := f.events(bot); len(ev) != 1 || ev[0].outcome != "restarted" {
		t.Fatalf("補開照樣做完：%v", ev)
	}
}

func TestAnUnreachableRemoteHostLosesNothingAndRevivesNothing(t *testing.T) {
	f := newFx(t)
	f.offline.Store("far", true)
	bot := f.bot("far", "p-far", 1)
	run := f.run(bot, "running", nil)
	if err := f.reconciler(errors.New("herdr snapshot unreachable")).ReconcileHost(context.Background(), "far"); err == nil {
		t.Fatal("連不上：整輪跳過")
	}
	f.r.Quiesce()
	if runs := f.runs(bot); len(runs) != 1 || runs[0].state != "running" {
		t.Fatalf("run 沒被收、沒有補開：%v %s", runs, run)
	}
	if len(f.events(bot)) != 0 {
		t.Fatal("沒有 inbox")
	}
}

func TestARemoteHostThatDisconnectsBeforeRevivalIsSkippedWithoutAnAttempt(t *testing.T) {
	f := newFx(t)
	bot := f.bot("late-offline", "p-far", 1)
	lost := f.lostRun(bot, LostReason)
	f.r.d.BeforeStart = func(context.Context, string) { f.offline.Store("far", true) }
	f.r.Revive(context.Background(), "far", []reconcile.Lost{lost})
	if len(f.runs(bot)) != 1 {
		t.Fatal("offline host is not restarted")
	}
	if len(f.events(bot)) != 0 {
		t.Fatal("offline is skipped, not counted as a failed attempt")
	}
}

func TestReviveOnlyTrustsARunWhoseRecordedExitIsTheReconcileOne(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("claimed")
	lost := f.lostRun(bot, "pane exited")
	f.r.Revive(context.Background(), "local", []reconcile.Lost{lost})
	if len(f.runs(bot)) != 1 || len(f.events(bot)) != 0 {
		t.Fatal("原因是 pane exited：不拉起來")
	}
}

func TestAnAutostartRevivalDoesNotOverrideAUserStartThenStopRace(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("revive-user-stop-race")
	lost := f.lostRun(bot, LostReason)
	f.r.d.BeforeStart = func(context.Context, string) {
		user := f.run(bot, "running", nil)
		f.exitRun(user, "stopped")
	}
	f.r.Revive(context.Background(), "local", []reconcile.Lost{lost})
	if len(f.runs(bot)) != 2 {
		t.Fatalf("補開不能多啟動第三個 run：%v", f.runs(bot))
	}
	if f.active(bot) {
		t.Fatal("使用者的 stop 保持有效")
	}
	if len(f.events(bot)) != 0 {
		t.Fatal("使用者接手後不算 revive attempt")
	}
}

func TestABotThatKeepsGettingLostIsRestartedAFewTimesThenOnlyReported(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("flappy")
	f.run(bot, "running", nil)
	rec := f.reconciler(nil)
	for range 5 {
		if err := rec.ReconcileHost(context.Background(), "local"); err != nil {
			t.Fatal(err)
		}
		f.r.Quiesce()
	}
	if runs := f.runs(bot); len(runs) != 4 {
		t.Fatalf("原本那顆＋最多 3 次重開：%v", runs)
	}
	ev := f.events(bot)
	if len(ev) != 4 || count(ev, "restarted") != 3 || count(ev, "backoff") != 1 {
		t.Fatalf("每次遺失都通知（第 5 輪已經沒有 run 可丟）：%v", ev)
	}
	if f.active(bot) {
		t.Fatal("退避之後留在停掉的狀態，交給 supervisor")
	}
}

func TestTheRestartLimitSurvivesADaemonRestart(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("flappy-restart")
	f.priorRestarts(bot)
	f.run(bot, "running", nil)
	if err := f.reconciler(nil).ReconcileHost(context.Background(), "local"); err != nil {
		t.Fatal(err)
	}
	f.r.Quiesce()
	if f.active(bot) {
		t.Fatal("重啟 daemon 不該重設 30 分鐘內 3 次的上限")
	}
	ev := f.events(bot)
	if len(ev) != MaxRestarts+1 || count(ev, "restarted") != MaxRestarts || count(ev, "backoff") != 1 {
		t.Fatalf("第 4 次遺失只留告警：%v", ev)
	}
}

func TestABotWhosePaneTheSweepSawVanishIsRevivedToo(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("gone")
	run := f.run(bot, "running", nil)
	f.exitRun(run, PaneGoneReason)
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	runs := f.runs(bot)
	if len(runs) != 2 || runs[0] != (runRow{"exited", PaneGoneReason}) || runs[1].state != "running" {
		t.Fatalf("舊的收掉、新的起來：%v", runs)
	}
	ev := f.events(bot)
	if len(ev) != 1 || ev[0].outcome != "restarted" || ev[0].reason != "pane_gone" || ev[0].lostRun != run {
		t.Fatalf("%v", ev)
	}
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if len(f.runs(bot)) != 2 {
		t.Fatal("second sweep must not revive again")
	}
}

func TestNothingIsRevivedOnceShutdownHasBegun(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("shutting-down")
	run := f.run(bot, "running", nil)
	f.exitRun(run, PaneGoneReason)
	f.bg.Stop()
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if runs := f.runs(bot); len(runs) != 1 || runs[0] != (runRow{"exited", PaneGoneReason}) {
		t.Fatalf("關機之後不再開新的 run：%v", runs)
	}
	if len(f.events(bot)) != 0 {
		t.Fatal("關機之後不寫 bot_lost")
	}
	if f.r.Pending() != 0 {
		t.Fatal("pending")
	}
}

func TestAReviveInFlightIsAwaitedByGracefulShutdown(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("awaited-by-shutdown")
	run := f.run(bot, "running", nil)
	f.exitRun(run, PaneGoneReason)
	f.r.SweepLostByPaneGone(context.Background())
	f.bg.Wait()
	if f.r.Pending() != 0 {
		t.Fatal("Wait() 回來時補開已經做完")
	}
	if runs := f.runs(bot); len(runs) != 2 || runs[1].state != "running" {
		t.Fatalf("做完了：舊的收掉、新的起來：%v", runs)
	}
}

func (f *fx) reviveParkedOnAHeldLock(bot string) ports.BotLockGuard {
	f.t.Helper()
	lost := f.lostRun(bot, LostReason)
	held, err := f.locks.LockBot(context.Background(), ports.BotID(bot))
	if err != nil {
		f.t.Fatal(err)
	}
	reached, release := f.gate(bot)
	close(release)
	f.r.SpawnRevive("local", []reconcile.Lost{lost})
	<-reached
	return held
}

func TestAReviveThatFindsItsBotLockedWaitsForTheLockAndThenStartsIt(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("revive-bot-locked")
	held := f.reviveParkedOnAHeldLock(bot)
	if f.active(bot) {
		t.Fatal("鎖還被握著：不能開新的 run")
	}
	held.Unlock()
	f.r.Quiesce()
	runs := f.runs(bot)
	if len(runs) != 2 || runs[0] != (runRow{"exited", LostReason}) || runs[1].state != "running" {
		t.Fatalf("鎖放開之後補開：%v", runs)
	}
	ev := f.events(bot)
	if len(ev) != 1 || ev[0].outcome != "restarted" || ev[0].reason != "agent_not_found_during_reconcile" {
		t.Fatalf("決定寫進 bot_lost：%v", ev)
	}
	if f.r.Pending() != 0 {
		t.Fatal("pending")
	}
}

func TestAReviveWaitingOnABotLockGivesUpAtShutdownAndDoesNotHoldUpTheWait(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("revive-bot-locked-shutdown")
	held := f.reviveParkedOnAHeldLock(bot)
	before := f.runs(bot)
	f.bg.Stop()
	if left := f.bg.WaitFor(60 * time.Second); len(left) != 0 {
		t.Fatalf("關機開始後補開不能在 bot 鎖上等：%v", left)
	}
	held.Unlock()
	if after := f.runs(bot); len(after) != len(before) {
		t.Fatalf("關機中不開新的 run：%v", after)
	}
	if f.active(bot) || len(f.events(bot)) != 0 {
		t.Fatal("關機中不寫決定，交給下一次開機的對帳")
	}
	if f.r.Pending() != 0 {
		t.Fatal("補開的計數照常歸零")
	}
}

func TestAPaneTheUserClosedIsStillNotRevived(t *testing.T) {
	f := newFx(t)
	closed := f.autostartBot("closed-by-user")
	stopped := f.autostartBot("stopped-by-user")
	plain := f.bot("plain-gone", "p-local", 0)
	child := f.autostartBot("child-gone")
	f.exec("UPDATE bots SET managed_by='child' WHERE id=?", child)
	f.lostRun(closed, "pane exited")
	f.lostRun(plain, PaneGoneReason)
	f.lostRun(child, PaneGoneReason)
	f.lostRun(stopped, "stopped")
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	for _, b := range []string{closed, stopped, plain, child} {
		if len(f.runs(b)) != 1 || f.active(b) || len(f.events(b)) != 0 {
			t.Fatalf("%s：不補開", b)
		}
	}
}

func TestALostRunThatCouldNotBeRestartedIsDecidedOnceNotEverySweep(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("no-identity")
	f.lostRun(bot, PaneGoneReason)
	f.mu.Lock()
	f.startErr = errors.New("identity no-such-identity is not on this host")
	f.mu.Unlock()
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	ev := f.events(bot)
	if len(ev) != 1 || ev[0].outcome != "failed" || ev[0].err == "" || len(f.runs(bot)) != 1 {
		t.Fatalf("%v", ev)
	}
	f.mu.Lock()
	f.startErr = nil
	f.mu.Unlock()
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if len(f.runs(bot)) != 1 || len(f.events(bot)) != 1 {
		t.Fatal("已經決定過的 lost run 不再補開")
	}
}

func TestABackoffDecisionForALostRunIsNotReversedWhenTheWindowSlides(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("backoff-slides")
	f.priorRestarts(bot)
	f.lostRun(bot, PaneGoneReason)
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if f.active(bot) {
		t.Fatal("第一輪：額度用完，不再開")
	}
	f.exec("UPDATE supervisor_inbox SET created_at='2020-01-01T00:00:00.000Z' WHERE event_key LIKE ?", "bot_lost:"+bot+":prior-%")
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if f.active(bot) || len(f.runs(bot)) != 1 {
		t.Fatal("backoff 的決定不能因為窗口滑動就翻案")
	}
}

func TestPaneGoneRevivalRespectsTheBackoffWindow(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("gone-flappy")
	f.priorRestarts(bot)
	f.lostRun(bot, PaneGoneReason)
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if f.active(bot) || len(f.runs(bot)) != 1 {
		t.Fatal("退避額度用完：不再開")
	}
	ev := f.events(bot)
	if count(ev, "backoff") != 1 || count(ev, "restarted") != MaxRestarts {
		t.Fatalf("%v", ev)
	}
}

func TestAHandedOffPaneGoneBotIsNotRevivedOrReported(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("handed-off-lost")
	run := f.run(bot, "running", nil)
	f.exec("UPDATE projects SET handed_off_to='mac' WHERE id='p-local'")
	f.exitRun(run, PaneGoneReason)
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if runs := f.runs(bot); len(runs) != 1 || runs[0] != (runRow{"exited", PaneGoneReason}) {
		t.Fatalf("%v", runs)
	}
	if len(f.events(bot)) != 0 {
		t.Fatal("移交專案不寫 bot_lost，也不消耗重開退避額度")
	}
	f.r.Revive(context.Background(), "local", []reconcile.Lost{{BotID: bot, RunID: run}})
	if len(f.events(bot)) != 0 || len(f.runs(bot)) != 1 {
		t.Fatal("handed-off bot passed in directly is refused too")
	}
}

func TestReasonSlug(t *testing.T) {
	for in, want := range map[string]string{
		"agent not found during reconcile": "agent_not_found_during_reconcile",
		"pane gone":                        "pane_gone",
		"é-x":                              "__x",
	} {
		if got := ReasonSlug(in); got != want {
			t.Fatalf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestDuringHerdrMaintenanceOrAnUnreadableMaintenanceStateNothingIsRevived(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("maint")
	lost := f.lostRun(bot, LostReason)
	f.maint.Store(true)
	f.r.Revive(context.Background(), "local", []reconcile.Lost{lost})
	f.maint.Store(false)
	boom := errors.New("maintenance file unreadable")
	f.maintErr.Store(&boom)
	f.r.Revive(context.Background(), "local", []reconcile.Lost{lost})
	if len(f.runs(bot)) != 1 || len(f.events(bot)) != 0 {
		t.Fatal("維護中或讀不到維護狀態：不動")
	}
	f.maintErr.Store(nil)
	f.r.Revive(context.Background(), "local", []reconcile.Lost{lost})
	if len(f.runs(bot)) != 2 {
		t.Fatal("維護結束後照常補開")
	}
}

func TestAPanickingStartIsRecordedAsFailedAndReleasesTheLock(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("panicky")
	lost := f.lostRun(bot, LostReason)
	f.mu.Lock()
	f.startHook = func(string) { panic("boom") }
	f.mu.Unlock()
	f.r.Revive(context.Background(), "local", []reconcile.Lost{lost})
	ev := f.events(bot)
	if len(ev) != 1 || ev[0].outcome != "failed" {
		t.Fatalf("%v", ev)
	}
	g, ok := f.locks.TryLockBot(ports.BotID(bot))
	if !ok {
		t.Fatal("bot lock leaked after a panicking start")
	}
	g.Unlock()
}

func TestABackoffDecisionDoesNotStartAndReleasesTheLockBeforeReporting(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("backoff-lock")
	f.priorRestarts(bot)
	lost := f.lostRun(bot, LostReason)
	f.r.Revive(context.Background(), "local", []reconcile.Lost{lost})
	if len(f.runs(bot)) != 1 {
		t.Fatal("backoff must not start")
	}
	g, ok := f.locks.TryLockBot(ports.BotID(bot))
	if !ok {
		t.Fatal("bot lock leaked after backoff")
	}
	g.Unlock()
}

func TestTheSweepOnlyLooksBackThirtyMinutes(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("old-gone")
	run := f.run(bot, "running", nil)
	f.exec("UPDATE runs SET state='exited', exit_reason=?, ended_at=? WHERE id=?", PaneGoneReason, db.IsoIn(-31*60), run)
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if len(f.runs(bot)) != 1 {
		t.Fatal("older than the lookback: not swept")
	}
	f.exec("UPDATE runs SET ended_at=? WHERE id=?", db.IsoIn(-29*60), run)
	f.r.SweepLostByPaneGone(context.Background())
	f.r.Quiesce()
	if len(f.runs(bot)) != 2 {
		t.Fatal("inside the lookback: swept")
	}
}

func TestARestartOutsideTheWindowDoesNotCountTowardsTheLimit(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("old-restarts")
	f.priorRestarts(bot)
	f.exec("UPDATE supervisor_inbox SET created_at=? WHERE bot_id=?", db.IsoIn(-31*60), bot)
	ok, err := f.r.TakeSlot(context.Background(), bot)
	if err != nil || !ok {
		t.Fatalf("restarts older than 30 minutes free the slot: %v %v", ok, err)
	}
	f.exec("UPDATE supervisor_inbox SET created_at=? WHERE bot_id=?", db.IsoIn(-29*60), bot)
	if ok, _ := f.r.TakeSlot(context.Background(), bot); ok {
		t.Fatal("three restarts inside 30 minutes use up the slot")
	}
	f.exec("UPDATE supervisor_inbox SET payload_json='{\"outcome\":\"backoff\"}' WHERE bot_id=?", bot)
	if ok, _ := f.r.TakeSlot(context.Background(), bot); !ok {
		t.Fatal("backoff reports do not count as restarts")
	}
}

func TestADeletedBotOrAnotherHostOrALiveRunIsNotRevived(t *testing.T) {
	f := newFx(t)
	deleted := f.autostartBot("deleted")
	f.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), deleted)
	moved := f.autostartBot("moved")
	live := f.autostartBot("live")
	a := f.lostRun(deleted, LostReason)
	b := f.lostRun(moved, LostReason)
	f.run(live, "running", nil)
	c := f.lostRun(live, LostReason)
	f.r.Revive(context.Background(), "local", []reconcile.Lost{a, c})
	f.r.Revive(context.Background(), "far", []reconcile.Lost{b})
	for _, id := range []string{deleted, moved} {
		if len(f.runs(id)) != 1 || len(f.events(id)) != 0 {
			t.Fatalf("%s must be left alone", id)
		}
	}
	if len(f.runs(live)) != 2 || len(f.events(live)) != 0 {
		t.Fatal("a bot that already runs again is not revived")
	}
}

func TestTheSweeperWaitsThirtySecondsBeforeEachSweepAndStopsAtShutdown(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("swept")
	f.lostRun(bot, PaneGoneReason)
	waits := make(chan time.Duration)
	goOn := make(chan bool)
	f.r.wait = func(ctx context.Context, d time.Duration) bool {
		select {
		case waits <- d:
		case <-ctx.Done():
			return false
		}
		select {
		case ok := <-goOn:
			return ok
		case <-ctx.Done():
			return false
		}
	}
	f.bg.SpawnRestartable(SweeperLoopName, f.r.RunPaneGoneSweeper)
	if d := <-waits; d != 30*time.Second {
		t.Fatalf("first delay %v", d)
	}
	f.r.Quiesce()
	if len(f.runs(bot)) != 1 {
		t.Fatal("no sweep before the first delay")
	}
	goOn <- true
	if d := <-waits; d != 30*time.Second {
		t.Fatalf("period %v", d)
	}
	f.r.Quiesce()
	if len(f.runs(bot)) != 2 {
		t.Fatal("a sweep after the delay revives the bot")
	}
	f.bg.Stop()
	if left := f.bg.WaitFor(10 * time.Second); len(left) != 0 {
		t.Fatalf("sweeper still running: %v", left)
	}
}

func TestAnIncompleteReviverFailsClosed(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	var _ reconcile.Reviver = (*Reviver)(nil)
}

func TestFailedRestartsCountTowardsTheLimitToo(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("keeps-failing")
	f.priorOutcomes(bot, "failed")
	f.r.Revive(context.Background(), "local", []reconcile.Lost{f.lostRun(bot, LostReason)})
	if len(f.runs(bot)) != 1 {
		t.Fatal("three failed starts inside the window use up the slot")
	}
	if ev := f.events(bot); count(ev, "backoff") != 1 {
		t.Fatalf("%v", ev)
	}
}

func TestOnlyTheLatestRunOfABotCanBeRevived(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("older-lost")
	older := f.lostRun(bot, LostReason)
	f.lostRun(bot, LostReason)
	f.r.Revive(context.Background(), "local", []reconcile.Lost{older})
	if len(f.runs(bot)) != 2 || len(f.events(bot)) != 0 {
		t.Fatal("a newer run exists: the older lost run is stale and must not be acted on")
	}
}

func TestAStoppedRunIsNotTreatedAsLostWhateverItsReason(t *testing.T) {
	f := newFx(t)
	bot := f.autostartBot("stopped-state")
	why := LostReason
	run := f.run(bot, "stopped", &why)
	f.r.Revive(context.Background(), "local", []reconcile.Lost{{BotID: bot, RunID: run}})
	if len(f.runs(bot)) != 1 || len(f.events(bot)) != 0 {
		t.Fatal("only an exited run can be lost")
	}
}

func TestTheSweepListsOnlyTheLatestRunOfBotsInProjectsStillHere(t *testing.T) {
	f := newFx(t)
	here := f.autostartBot("here")
	superseded := f.autostartBot("superseded")
	far := f.bot("far-gone", "p-far", 1)
	gone := f.lostRun(here, PaneGoneReason)
	f.lostRun(superseded, PaneGoneReason)
	f.run(superseded, "running", nil)
	farLost := f.lostRun(far, PaneGoneReason)
	f.exec("UPDATE projects SET handed_off_to='mac' WHERE id='p-far'")
	got, err := f.r.paneGoneLost(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got["local"]) != 1 || got["local"][0] != gone {
		t.Fatalf("only the latest pane-gone run of a project still here: %v (far %v)", got, farLost)
	}
}
