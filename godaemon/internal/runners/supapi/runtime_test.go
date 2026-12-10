package supapi

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type fakeLoopController struct {
	mu         sync.Mutex
	reconciles int
	ticks      int
	done       []string
	late       []string
	block      chan struct{}
}

func (f *fakeLoopController) Reconcile(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reconciles++
}

func (f *fakeLoopController) Tick(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ticks++
}

func (f *fakeLoopController) OnTurnDone(_ context.Context, turnID, status string) {
	f.mu.Lock()
	block := f.block
	f.block = nil
	f.done = append(f.done, turnID+":"+status)
	f.mu.Unlock()
	if block != nil {
		<-block
	}
}

func (f *fakeLoopController) LateReplyForTurn(_ context.Context, turnID, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.late = append(f.late, turnID+":"+status)
}

func (f *fakeLoopController) snapshot() (int, int, []string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reconciles, f.ticks, append([]string(nil), f.done...), append([]string(nil), f.late...)
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(what)
}

func newLoop(t *testing.T, e *env) (*Loop, *fakeLoopController, *appstate.Background) {
	t.Helper()
	bg := appstate.NewBackground()
	ctl := &fakeLoopController{}
	l := &Loop{Store: e.store, Spawner: bg, Turns: eventbus.NewTurnBus(), Controller: ctl,
		tick: 20 * time.Millisecond, readRetry: 10 * time.Millisecond, panicDelay: []time.Duration{5 * time.Millisecond}}
	t.Cleanup(func() {
		bg.Stop()
		if left := bg.WaitFor(5 * time.Second); left != nil {
			t.Errorf("background tasks did not stop: %v", left)
		}
		LiveGeneration.Store(-1)
	})
	return l, ctl, bg
}

func (e *env) setGeneration(gen int64) {
	e.exec("UPDATE supervisors SET generation=? WHERE id=?", gen, store.SupervisorID)
}

func (e *env) hideSupervisors()   { e.ddl("ALTER TABLE supervisors RENAME TO supervisors_hidden") }
func (e *env) unhideSupervisors() { e.ddl("ALTER TABLE supervisors_hidden RENAME TO supervisors") }

func TestAControllerRetriesAFailedGenerationReadThenReleasesItsLatchWhenSuperseded(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	const gen = 7_300_041
	e.setGeneration(gen)
	var seen atomic.Bool
	l.readFailed = func() { seen.Store(true) }

	e.hideSupervisors()
	l.Spawn(gen)
	eventually(t, "a failed generation read must be observed as a retryable error, not as a stale generation", seen.Load)
	if got := LiveGeneration.Load(); got != gen {
		t.Fatalf("a failed read must not retire the loop: live=%d", got)
	}

	e.unhideSupervisors()
	e.setGeneration(gen + 1)
	eventually(t, "after a real generation change the retiring loop must release its own latch", func() bool { return LiveGeneration.Load() == -1 })
}

func TestAPanickingControllerIsRestartedWithoutLosingItsGeneration(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	const gen = 7_300_042
	e.setGeneration(gen)
	var entries atomic.Int64
	l.enter = func(g int64) {
		if entries.Add(1) == 1 && g == gen {
			panic("test-injected supervisor controller panic")
		}
	}

	l.Spawn(gen)
	eventually(t, "a panicked controller generation must restart itself", func() bool { return entries.Load() >= 2 })
	if got := LiveGeneration.Load(); got != gen {
		t.Fatalf("the restarted generation owns the latch: live=%d", got)
	}
	e.setGeneration(gen + 1)
	eventually(t, "the restarted task retires after a generation change", func() bool { return LiveGeneration.Load() == -1 })
}

func TestAnUnreadableSupervisorRowAtBootIsRetriedUntilTheControllerStarts(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	const gen = 7_300_001
	e.exec("UPDATE supervisors SET bot_id='b-boot', generation=? WHERE id=?", gen, store.SupervisorID)
	e.hideSupervisors()

	l.RespawnWith(e.ctx, []time.Duration{20 * time.Millisecond})
	if LiveGeneration.Load() == gen {
		t.Fatal("讀不到：這一刻還起不來")
	}
	e.unhideSupervisors()
	eventually(t, "讀得到之後 controller 仍沒被起（沒有重試）", func() bool { return LiveGeneration.Load() == gen })
}

func TestRespawnStartsNothingWithoutAConfiguredManager(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	e.setGeneration(5)
	l.Respawn(e.ctx)
	time.Sleep(30 * time.Millisecond)
	if got := LiveGeneration.Load(); got != -1 {
		t.Fatalf("no manager bot: nothing to run, live=%d", got)
	}
}

func TestSpawningTheSameGenerationTwiceKeepsOneLoopAndShutdownRefusesNewOnes(t *testing.T) {
	e := newEnv(t)
	l, ctl, bg := newLoop(t, e)
	const gen = 7_300_050
	e.setGeneration(gen)
	var entries atomic.Int64
	l.enter = func(int64) { entries.Add(1) }
	l.Spawn(gen)
	l.Spawn(gen)
	eventually(t, "the loop reconciles on entry", func() bool { r, _, _, _ := ctl.snapshot(); return r >= 1 })
	eventually(t, "the loop ticks", func() bool { _, n, _, _ := ctl.snapshot(); return n >= 2 })
	if n := entries.Load(); n != 1 {
		t.Fatalf("one generation runs one loop, got %d entries", n)
	}
	bg.Stop()
	eventually(t, "shutdown ends the loop and frees the latch", func() bool { return LiveGeneration.Load() == -1 })
	l.Spawn(gen + 1)
	if got := LiveGeneration.Load(); got != -1 {
		t.Fatalf("no new controller after shutdown: live=%d", got)
	}
}

func TestOnlyFinishedWorkerTurnsAreSettledNotTheManagersOwn(t *testing.T) {
	e := newEnv(t)
	l, ctl, _ := newLoop(t, e)
	l.tick = time.Hour
	const gen = 7_300_060
	e.setGeneration(gen)
	h := e.agmRole()
	manager := h.Get("X-AM-Bot-Id")
	e.bot("b-worker", "worker", "w-tok")
	l.Spawn(gen)
	eventually(t, "the loop subscribes and reconciles", func() bool { r, _, _, _ := ctl.snapshot(); return r >= 1 })

	l.Turns.Send(eventbus.TurnEvent{BotID: "b-worker", TurnID: "t-run", Status: "running"})
	l.Turns.Send(eventbus.TurnEvent{BotID: ports.BotID(manager), TurnID: "t-mgr", Status: "completed"})
	l.Turns.Send(eventbus.TurnEvent{BotID: "b-worker", TurnID: "t-ok", Status: "completed"})
	l.Turns.Send(eventbus.TurnEvent{BotID: "b-worker", TurnID: "t-bad", Status: "failed"})
	eventually(t, "worker turns settle", func() bool { _, _, d, _ := ctl.snapshot(); return len(d) == 2 })
	_, _, done, late := ctl.snapshot()
	want := []string{"t-ok:completed", "t-bad:failed"}
	if len(done) != 2 || done[0] != want[0] || done[1] != want[1] || len(late) != 2 || late[0] != want[0] || late[1] != want[1] {
		t.Fatalf("done=%v late=%v, want %v for both", done, late, want)
	}
}

func TestALaggedTurnReceiverReconcilesFromTheDatabase(t *testing.T) {
	e := newEnv(t)
	l, ctl, _ := newLoop(t, e)
	l.tick = time.Hour
	const gen = 7_300_070
	e.setGeneration(gen)
	e.bot("b-worker", "worker", "w-tok")
	release := make(chan struct{})
	ctl.block = release
	l.Spawn(gen)
	eventually(t, "the loop subscribes and reconciles", func() bool { r, _, _, _ := ctl.snapshot(); return r >= 1 })
	l.Turns.Send(eventbus.TurnEvent{BotID: "b-worker", TurnID: "t-first", Status: "completed"})
	eventually(t, "the first event is being handled", func() bool { _, _, d, _ := ctl.snapshot(); return len(d) == 1 })
	for i := 0; i < eventbus.Capacity+10; i++ {
		l.Turns.Send(eventbus.TurnEvent{BotID: "b-worker", TurnID: "t-flood", Status: "running"})
	}
	close(release)
	eventually(t, "a lagged receiver must reconcile instead of trusting the stream", func() bool { r, _, _, _ := ctl.snapshot(); return r >= 2 })
}

type fakeSwitchPorts struct {
	mu        sync.Mutex
	recorded  []string
	recordErr error
	applies   bool
	applied   int
	stops     int
	starts    []string
	resetAt   *string
	stopErr   error
	startErr  error
	onApply   func()
}

func (f *fakeSwitchPorts) QuotaResetAt(context.Context, string) *string { return f.resetAt }

func (f *fakeSwitchPorts) RecordModel(_ context.Context, botID, model, effort string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordErr != nil {
		return f.recordErr
	}
	f.recorded = append(f.recorded, botID+"|"+model+"|"+effort)
	return nil
}

func (f *fakeSwitchPorts) ApplyLiveSetting(context.Context, string, []string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied++
	if f.onApply != nil {
		f.onApply()
	}
	return f.applies
}

func (f *fakeSwitchPorts) StopBot(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	return f.stopErr
}

func (f *fakeSwitchPorts) StartManager(_ context.Context, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, note)
	return f.startErr
}

func newSwitch(e *env) (*Switch, *fakeSwitchPorts, *[]int64) {
	p := &fakeSwitchPorts{}
	spawned := &[]int64{}
	return &Switch{Store: e.store, Ports: p, Emit: e.emits.emit, Spawn: func(g int64) { *spawned = append(*spawned, g) }}, p, spawned
}

func (e *env) managerBot() string {
	e.bot("b-mgr", "agm-mgr", "m-tok")
	if err := store.SetEnv(e.ctx, e.store, "b-mgr", "p-agm", "/tmp"); err != nil {
		e.t.Fatal(err)
	}
	return "b-mgr"
}

func (e *env) run(botID, state, agentStatus string) {
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,?,?,?)", db.NewULID(), botID, state, agentStatus, db.Now())
}

func TestASwitchWhoseConfigWriteFailsIsNotRecordedAsDone(t *testing.T) {
	e := newEnv(t)
	e.managerBot()
	w, p, spawned := newSwitch(e)
	p.recordErr = errors.New("config.toml is half written")

	ok, err := w.SwitchCandidate(e.ctx, "opus", "test", nil)
	lc := wantLc(t, err, ports.LcUpstream, "")
	if ok || lc.Message != "could not record the model switch in config.toml; not switched, will retry: config.toml is half written" {
		t.Fatalf("ok=%v message=%q", ok, lc.Message)
	}
	if got := e.scalarString("SELECT active_model FROM supervisors"); got != "fable" {
		t.Fatalf("沒切成，下一輪 tick 還會再決定、再試；active_model=%s", got)
	}
	if len(*spawned) != 0 {
		t.Fatalf("a failed switch spawns nothing: %v", *spawned)
	}
}

func TestASwitchIsRefusedWithoutAManagerOrWhileItIsMidTurn(t *testing.T) {
	e := newEnv(t)
	w, p, _ := newSwitch(e)
	_, err := w.SwitchCandidate(e.ctx, "opus", "test", nil)
	wantLc(t, err, ports.LcConflict, "not_configured")

	bot := e.managerBot()
	if ok, err := w.SwitchCandidate(e.ctx, "fable", "test", nil); ok || err != nil {
		t.Fatalf("already on that model: ok=%v err=%v", ok, err)
	}
	e.run(bot, "running", "working")
	_, err = w.SwitchCandidate(e.ctx, "opus", "test", nil)
	lc := wantLc(t, err, ports.LcConflict, "busy")
	if lc.Body["liveness"] != "busy" || len(p.recorded) != 0 {
		t.Fatalf("body=%v recorded=%v", lc.Body, p.recorded)
	}
	e.exec("UPDATE runs SET state='starting'")
	lc = wantLc(t, func() error { _, err := w.SwitchCandidate(e.ctx, "opus", "test", nil); return err }(), ports.LcConflict, "busy")
	if lc.Body["liveness"] != "starting" {
		t.Fatalf("liveness=%v", lc.Body["liveness"])
	}
}

func TestASecondSwitchInsideTheCooldownWaitsForQuotaInsteadOfFlapping(t *testing.T) {
	e := newEnv(t)
	e.managerBot()
	w, p, spawned := newSwitch(e)
	reset := "2999-01-01T00:00:00.000Z"
	p.resetAt = &reset
	e.exec("UPDATE supervisors SET fallback_tries=1, cooldown_until=?", db.IsoIn(600))

	ok, err := w.SwitchCandidate(e.ctx, "opus", "quota", nil)
	if ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got := e.scalarString("SELECT status FROM supervisors"); got != "waiting_quota" {
		t.Fatalf("status=%s", got)
	}
	if got := e.scalarString("SELECT quota_reset_at FROM supervisors"); got != reset {
		t.Fatalf("quota_reset_at=%s", got)
	}
	if len(p.recorded) != 0 || len(*spawned) != 0 || e.emits.kinds[len(e.emits.kinds)-1] != "supervisor_changed" {
		t.Fatalf("recorded=%v spawned=%v emits=%v", p.recorded, *spawned, e.emits.kinds)
	}
}

func TestAnExpiredCooldownClearsTheBudgetAndAStoppedManagerIsSwitchedOnRecordOnly(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	w, p, spawned := newSwitch(e)
	e.exec("UPDATE supervisors SET fallback_tries=1, cooldown_until='2020-01-01T00:00:00Z', effort='high'")

	ok, err := w.SwitchCandidate(e.ctx, "opus", "requested", nil)
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if len(p.recorded) != 1 || p.recorded[0] != bot+"|claude-opus-5-5|high" {
		t.Fatalf("recorded=%v", p.recorded)
	}
	if p.applied != 0 || p.stops != 0 || len(p.starts) != 0 {
		t.Fatalf("a stopped manager is neither live-applied nor restarted: %+v", p)
	}
	if got := e.scalarString("SELECT active_model FROM supervisors"); got != "opus" {
		t.Fatalf("active_model=%s", got)
	}
	if got := e.scalarInt("SELECT fallback_tries FROM supervisors"); got != 1 {
		t.Fatalf("an expired cooldown resets the budget before this switch counts as the first try: fallback_tries=%d", got)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got != "switched to opus: requested" {
		t.Fatalf("status_detail=%s", got)
	}
	gen := e.scalarInt("SELECT generation FROM supervisors")
	if len(*spawned) != 1 || (*spawned)[0] != gen {
		t.Fatalf("spawned=%v gen=%d", *spawned, gen)
	}
	last := e.emits.all[len(e.emits.all)-1]
	if last["model"] != "opus" || last["generation"] != gen || last["applied_live"] != false || last["restarted"] != false {
		t.Fatalf("emit=%v", last)
	}
}

func TestAnIdleManagerWhoseLiveSwitchDoesNotTakeIsRestartedOnTheNewModel(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	e.run(bot, "running", "idle")
	w, p, _ := newSwitch(e)

	ok, err := w.SwitchCandidate(e.ctx, "opus", "quota", nil)
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if p.applied != 1 || p.stops != 1 || len(p.starts) != 1 || p.starts[0] != "switched to opus: quota（重啟套用）" {
		t.Fatalf("%+v", p)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got == "switched to opus: quota" {
		t.Fatal("a restart writes its own status; the plain switched note is only for the no-restart path")
	}

	e2 := newEnv(t)
	bot2 := e2.managerBot()
	e2.run(bot2, "running", "idle")
	w2, p2, _ := newSwitch(e2)
	p2.applies = true
	if ok, err := w2.SwitchCandidate(e2.ctx, "opus", "quota", nil); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if p2.stops != 0 || len(p2.starts) != 0 {
		t.Fatalf("a live switch that took needs no restart: %+v", p2)
	}
	if last := e2.emits.all[len(e2.emits.all)-1]; last["applied_live"] != true {
		t.Fatalf("emit=%v", last)
	}
}
