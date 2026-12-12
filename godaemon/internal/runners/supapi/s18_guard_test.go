package supapi

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type scheduledControllerTask struct {
	name string
	run  func(context.Context)
}

type controllerTaskRecorder struct {
	loops   []scheduledControllerTask
	retries []scheduledControllerTask
}

func (r *controllerTaskRecorder) Go(_ context.Context, name string, fn func(context.Context)) {
	r.loops = append(r.loops, scheduledControllerTask{name, fn})
}

func (r *controllerTaskRecorder) SpawnRestartable(name string, fn func(context.Context)) {
	r.retries = append(r.retries, scheduledControllerTask{name, fn})
}

func (*controllerTaskRecorder) Shutdown() <-chan struct{} { return nil }

func guardedLoop(t *testing.T, e *env, controller LoopController) (*Loop, *controllerTaskRecorder) {
	t.Helper()
	tasks := &controllerTaskRecorder{}
	t.Cleanup(func() { LiveGeneration.Store(-1) })
	return &Loop{Store: e.store, Spawner: tasks, Turns: eventbus.NewTurnBus(), Controller: controller}, tasks
}

type tickRecorder struct {
	fakeLoopController
	times  []time.Duration
	start  time.Time
	cancel context.CancelFunc
}

func (c *tickRecorder) Tick(context.Context) {
	c.times = append(c.times, time.Since(c.start))
	if len(c.times) == 2 {
		c.cancel()
	}
}

func TestTheFirstControllerTickIsImmediateAndTheNextWaitsOnePeriod(t *testing.T) {
	e := newEnv(t)
	const generation = 40
	e.setGeneration(generation)
	controller := &tickRecorder{}
	loop, tasks := guardedLoop(t, e, controller)
	loop.tick = time.Hour
	loop.Spawn(generation)
	if len(tasks.loops) != 1 || tasks.loops[0].name != "supervisor controller" {
		t.Fatalf("controller tasks = %+v", tasks.loops)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Hour)
		defer cancel()
		controller.start, controller.cancel = time.Now(), cancel
		tasks.loops[0].run(ctx)
		if want := []time.Duration{0, time.Hour}; !reflect.DeepEqual(controller.times, want) {
			t.Fatalf("tick times = %v, want %v", controller.times, want)
		}
	})
}

func TestARetiringGenerationLeavesTheSuccessorLatchIntact(t *testing.T) {
	e := newEnv(t)
	const old, next = 41, 42
	e.setGeneration(old)
	loop, tasks := guardedLoop(t, e, &fakeLoopController{})
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	loop.enter = func(_ int64) {
		close(entered)
		<-release
	}
	loop.Spawn(old)
	if len(tasks.loops) != 1 {
		t.Fatalf("old controller tasks = %d", len(tasks.loops))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func(run func(context.Context)) {
		defer close(done)
		run(ctx)
	}(tasks.loops[0].run)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the old generation never entered")
	}
	e.setGeneration(next)
	loop.Spawn(next)
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the old generation never retired")
	}
	if len(tasks.loops) != 2 || LiveGeneration.Load() != next {
		t.Fatalf("controller tasks = %d, live generation = %d", len(tasks.loops), LiveGeneration.Load())
	}
}

type retryLog struct {
	slog.Handler
	read func(slog.Record)
}

func (l retryLog) Handle(_ context.Context, record slog.Record) error {
	l.read(record)
	return nil
}

func TestStartupRetryFollowsTheScheduleAndRepeatsTheLastDelay(t *testing.T) {
	e := newEnv(t)
	const generation = 43
	e.exec("UPDATE supervisors SET bot_id='b-boot', generation=? WHERE id=?", generation, store.SupervisorID)
	loop, tasks := guardedLoop(t, e, &fakeLoopController{})
	e.hideSupervisors()
	loop.Respawn(e.ctx)
	if len(tasks.retries) != 1 || tasks.retries[0].name != "supervisor controller startup retry" || len(tasks.loops) != 0 {
		t.Fatalf("startup retries = %+v, loops = %+v", tasks.retries, tasks.loops)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var failures []time.Duration
		var resumed time.Duration
		prev := slog.Default()
		slog.SetDefault(slog.New(retryLog{Handler: prev.Handler(), read: func(record slog.Record) {
			switch record.Message {
			case "supervisor row still unreadable; will retry":
				failures = append(failures, time.Since(start))
				if len(failures) == 5 {
					e.unhideSupervisors()
				}
			case "supervisor row readable again; starting the AGM controller":
				resumed = time.Since(start)
			}
		}}))
		defer slog.SetDefault(prev)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		tasks.retries[0].run(ctx)
		want := []time.Duration{2 * time.Second, 7 * time.Second, 22 * time.Second, 82 * time.Second, 142 * time.Second}
		if !reflect.DeepEqual(failures, want) || resumed != 202*time.Second || len(tasks.loops) != 1 || LiveGeneration.Load() != generation {
			t.Fatalf("failed reads at %v, successful read at %v, loops=%d, generation=%d", failures, resumed, len(tasks.loops), LiveGeneration.Load())
		}
	})
}

func TestStartupRetryDoesNotStartAControllerWithoutAManager(t *testing.T) {
	e := newEnv(t)
	e.setGeneration(44)
	loop, tasks := guardedLoop(t, e, &fakeLoopController{})
	e.hideSupervisors()
	loop.Respawn(e.ctx)
	if len(tasks.retries) != 1 {
		t.Fatalf("startup retries = %d", len(tasks.retries))
	}
	e.unhideSupervisors()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		tasks.retries[0].run(ctx)
		if time.Since(start) != 2*time.Second || len(tasks.loops) != 0 || LiveGeneration.Load() != -1 {
			t.Fatalf("elapsed=%v loops=%d generation=%d", time.Since(start), len(tasks.loops), LiveGeneration.Load())
		}
	})
}

func TestControllerTimingDefaultsMatchRust(t *testing.T) {
	loop := &Loop{}
	if controllerTick != 10*time.Second || loop.tickEvery() != 10*time.Second ||
		currentReadRetry != 2*time.Second || loop.readRetryEvery() != 2*time.Second {
		t.Fatalf("tick=%v/%v, read retry=%v/%v", controllerTick, loop.tickEvery(), currentReadRetry, loop.readRetryEvery())
	}
	if want := []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 60 * time.Second}; !reflect.DeepEqual(RespawnRetry, want) {
		t.Fatalf("startup delays = %v, want %v", RespawnRetry, want)
	}
	wantPanic := []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second}
	if !reflect.DeepEqual(panicRetry, wantPanic) || !reflect.DeepEqual(loop.panicDelays(), wantPanic) {
		t.Fatalf("panic delays = %v/%v, want %v", panicRetry, loop.panicDelays(), wantPanic)
	}
}

func TestASwitchRecordsTheCooldownAndReplacesTheQuotaReset(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t.Cleanup(db.SetNowFunc(func() time.Time { return now }))
	for _, name := range []string{"replace", "clear"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			bot := e.managerBot()
			e.exec("UPDATE supervisors SET fallback_tries=1, cooldown_until='2020-01-01T00:00:00Z', quota_reset_at='2026-06-02T00:00:00.000Z', effort='high'")
			switcher, fake, _ := newSwitch(e)
			var reset *string
			if name == "replace" {
				value := "2026-06-03T00:00:00.000Z"
				reset = &value
			}
			if ok, err := switcher.SwitchCandidate(e.ctx, "opus", "quota", reset); !ok || err != nil {
				t.Fatalf("switched=%v err=%v", ok, err)
			}
			row, err := store.GetOrInit(e.ctx, e.store)
			if err != nil {
				t.Fatal(err)
			}
			if row.CooldownUntil == nil || *row.CooldownUntil != "2026-06-01T10:30:00.000Z" ||
				row.FallbackTries != 1 || !reflect.DeepEqual(row.QuotaResetAt, reset) {
				t.Fatalf("cooldown=%v fallback=%d quota reset=%v", row.CooldownUntil, row.FallbackTries, row.QuotaResetAt)
			}
			if want := []string{bot + "|claude-opus-5-5|high"}; !reflect.DeepEqual(fake.recorded, want) {
				t.Fatalf("model writes = %v, want %v", fake.recorded, want)
			}
		})
	}
}

func TestAnUnknownCandidateUsesFableInTheStoreConfigAndEvent(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	e.exec("UPDATE supervisors SET active_model='opus', effort='high'")
	switcher, fake, _ := newSwitch(e)
	if ok, err := switcher.SwitchCandidate(e.ctx, "unknown-model", "requested", nil); !ok || err != nil {
		t.Fatalf("switched=%v err=%v", ok, err)
	}
	if got := e.scalarString("SELECT active_model FROM supervisors"); got != "fable" {
		t.Fatalf("active model = %q", got)
	}
	if want := []string{bot + "|fable|high"}; !reflect.DeepEqual(fake.recorded, want) {
		t.Fatalf("model writes = %v, want %v", fake.recorded, want)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got != "switched to fable: requested" {
		t.Fatalf("status detail = %q", got)
	}
	if len(e.emits.all) != 1 || e.emits.all[0]["model"] != "fable" {
		t.Fatalf("events = %v", e.emits.all)
	}
}

type switchBoundaryPorts struct {
	*fakeSwitchPorts
	beforeRestart func()
	appliedBot    string
	appliedKeys   []string
	stoppedBot    string
	stopErr       error
	startErr      error
}

func (p *switchBoundaryPorts) ApplyLiveSetting(ctx context.Context, botID string, keys []string) bool {
	p.appliedBot, p.appliedKeys = botID, keys
	applied := p.fakeSwitchPorts.ApplyLiveSetting(ctx, botID, keys)
	if p.beforeRestart != nil {
		p.beforeRestart()
	}
	return applied
}

func (p *switchBoundaryPorts) StopBot(ctx context.Context, botID string) error {
	p.stoppedBot = botID
	_ = p.fakeSwitchPorts.StopBot(ctx, botID)
	return p.stopErr
}

func (p *switchBoundaryPorts) StartManager(ctx context.Context, note string) error {
	_ = p.fakeSwitchPorts.StartManager(ctx, note)
	return p.startErr
}

func TestARestartRechecksLivenessAfterTheLiveApply(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	e.run(bot, "running", "idle")
	switcher, fake, _ := newSwitch(e)
	ports := &switchBoundaryPorts{fakeSwitchPorts: fake, beforeRestart: func() {
		e.exec("UPDATE runs SET agent_status='working' WHERE bot_id=?", bot)
	}}
	switcher.Ports = ports
	if ok, err := switcher.SwitchCandidate(e.ctx, "opus", "quota", nil); !ok || err != nil {
		t.Fatalf("switched=%v err=%v", ok, err)
	}
	if fake.applied != 1 || ports.appliedBot != bot || !reflect.DeepEqual(ports.appliedKeys, []string{"model", "effort"}) ||
		fake.stops != 0 || len(fake.starts) != 0 {
		t.Fatalf("live apply=%d %q %v, stops=%d starts=%v", fake.applied, ports.appliedBot, ports.appliedKeys, fake.stops, fake.starts)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got != "switched to opus: quota" {
		t.Fatalf("status detail = %q", got)
	}
	if len(e.emits.all) != 1 || e.emits.all[0]["applied_live"] != false || e.emits.all[0]["restarted"] != false {
		t.Fatalf("events = %v", e.emits.all)
	}
}

func TestASwitchReportsWhetherTheRestartSucceededEvenIfStopFails(t *testing.T) {
	for _, stage := range []string{"stop", "start"} {
		t.Run(stage, func(t *testing.T) {
			e := newEnv(t)
			bot := e.managerBot()
			e.run(bot, "running", "idle")
			switcher, fake, spawned := newSwitch(e)
			ports := &switchBoundaryPorts{fakeSwitchPorts: fake}
			if stage == "stop" {
				ports.stopErr = errors.New("injected stop failure")
			} else {
				ports.startErr = errors.New("injected start failure")
			}
			switcher.Ports = ports
			if ok, err := switcher.SwitchCandidate(e.ctx, "opus", "quota", nil); !ok || err != nil {
				t.Fatalf("switched=%v err=%v", ok, err)
			}
			if fake.stops != 1 || ports.stoppedBot != bot || !reflect.DeepEqual(fake.starts, []string{"switched to opus: quota（重啟套用）"}) {
				t.Fatalf("stops=%d bot=%q starts=%v", fake.stops, ports.stoppedBot, fake.starts)
			}
			if got := e.scalarString("SELECT active_model FROM supervisors"); got != "opus" {
				t.Fatalf("active model = %q", got)
			}
			if got := e.scalarString("SELECT status_detail FROM supervisors"); (got == "switched to opus: quota") != (stage == "start") {
				t.Fatalf("status detail = %q", got)
			}
			gen := e.scalarInt("SELECT generation FROM supervisors")
			if !reflect.DeepEqual(*spawned, []int64{gen}) ||
				len(e.emits.all) != 1 || e.emits.all[0]["generation"] != gen || e.emits.all[0]["restarted"] != (stage == "stop") {
				t.Fatalf("spawned=%v events=%v", *spawned, e.emits.all)
			}
		})
	}
}
