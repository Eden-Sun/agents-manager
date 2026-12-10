package supapi

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type logWatch struct {
	mu   sync.Mutex
	msgs []string
}

func (w *logWatch) Enabled(context.Context, slog.Level) bool { return true }

func (w *logWatch) Handle(_ context.Context, r slog.Record) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.msgs = append(w.msgs, r.Message)
	return nil
}

func (w *logWatch) WithAttrs([]slog.Attr) slog.Handler { return w }

func (w *logWatch) WithGroup(string) slog.Handler { return w }

func (w *logWatch) count(prefix string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, m := range w.msgs {
		if strings.HasPrefix(m, prefix) {
			n++
		}
	}
	return n
}

func watchLogs(t *testing.T) *logWatch {
	t.Helper()
	w := &logWatch{}
	prev := slog.Default()
	slog.SetDefault(slog.New(w))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return w
}

const (
	logStillUnreadable = "supervisor row still unreadable"
	logReadableAgain   = "supervisor row readable again"
	logRetiring        = "supervisor controller retiring"
)

func TestTheFirstControllerTickFiresImmediately(t *testing.T) {
	e := newEnv(t)
	l, ctl, _ := newLoop(t, e)
	l.tick = time.Hour
	const gen = 7_300_080
	e.setGeneration(gen)
	l.Spawn(gen)
	eventually(t, "the first tick must not wait a whole period", func() bool { _, n, _, _ := ctl.snapshot(); return n >= 1 })
	time.Sleep(50 * time.Millisecond)
	if _, n, _, _ := ctl.snapshot(); n != 1 {
		t.Fatalf("after the first tick the next one waits a period, got %d ticks", n)
	}
}

func TestTheStartupRetryFollowsItsScheduleAndNeverGivesUp(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	logs := watchLogs(t)
	const gen = 7_300_081
	e.exec("UPDATE supervisors SET bot_id='b-boot', generation=? WHERE id=?", gen, store.SupervisorID)
	e.hideSupervisors()

	second := 400 * time.Millisecond
	l.RespawnWith(e.ctx, []time.Duration{5 * time.Millisecond, second})
	eventually(t, "the first retry must run and fail", func() bool { return logs.count(logStillUnreadable) >= 1 })
	failedAt := time.Now()
	e.unhideSupervisors()
	time.Sleep(second / 4)
	if time.Since(failedAt) < second/2 && (LiveGeneration.Load() == gen || logs.count(logStillUnreadable) != 1) {
		t.Fatalf("the second retry must wait the second delay, not reuse the first: live=%d failures=%d", LiveGeneration.Load(), logs.count(logStillUnreadable))
	}
	eventually(t, "a failed first retry must be followed by another, not abandoned", func() bool { return LiveGeneration.Load() == gen })
	if waited := time.Since(failedAt); waited < second*3/4 {
		t.Fatalf("the controller started %v after the first failure, before the second delay %v", waited, second)
	}
}

func TestTheStartupRetryKeepsTheLastDelayForEveryLaterAttempt(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	logs := watchLogs(t)
	const gen = 7_300_082
	e.exec("UPDATE supervisors SET bot_id='b-boot', generation=? WHERE id=?", gen, store.SupervisorID)
	e.hideSupervisors()

	l.RespawnWith(e.ctx, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	eventually(t, "attempts past the end of the table keep retrying on the last delay", func() bool { return logs.count(logStillUnreadable) >= 6 })
	e.unhideSupervisors()
	eventually(t, "the controller starts once the row is readable", func() bool { return LiveGeneration.Load() == gen })
}

func TestTheStartupRetryStartsNothingWithoutAConfiguredManager(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	logs := watchLogs(t)
	e.setGeneration(7_300_083)
	e.hideSupervisors()

	l.RespawnWith(e.ctx, []time.Duration{5 * time.Millisecond})
	eventually(t, "the retry must run and fail first", func() bool { return logs.count(logStillUnreadable) >= 1 })
	e.unhideSupervisors()
	eventually(t, "the retry must read the row again", func() bool { return logs.count(logReadableAgain) == 1 })
	time.Sleep(30 * time.Millisecond)
	if got := LiveGeneration.Load(); got != -1 {
		t.Fatalf("no manager bot on the retry path: nothing to run, live=%d", got)
	}
}

func TestARetiringGenerationDoesNotClearTheLatchOfItsSuccessor(t *testing.T) {
	e := newEnv(t)
	l, ctl, _ := newLoop(t, e)
	logs := watchLogs(t)
	const old, next = 7_300_084, 7_300_085
	e.setGeneration(old)
	l.Spawn(old)
	eventually(t, "the old generation runs", func() bool { r, _, _, _ := ctl.snapshot(); return r >= 1 })

	e.setGeneration(next)
	l.Spawn(next)
	eventually(t, "the old generation retires", func() bool { return logs.count(logRetiring) >= 1 })
	eventually(t, "the new generation runs", func() bool { r, _, _, _ := ctl.snapshot(); return r >= 2 })
	time.Sleep(50 * time.Millisecond)
	if got := LiveGeneration.Load(); got != next {
		t.Fatalf("the retiring generation released a latch it no longer owns: live=%d", got)
	}
	if n := logs.count(logRetiring); n != 1 {
		t.Fatalf("only the old generation retires, got %d", n)
	}
}

func TestControllerTimingConstantsMatchTheRustSources(t *testing.T) {
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	runtime := read("../../../../daemon/src/runners/supervisor/runtime.rs")
	for _, part := range []string{
		"const CURRENT_READ_RETRY: Duration = Duration::from_secs(2);",
		"const TICK: Duration = Duration::from_secs(10);",
		"let mut tick = tokio::time::interval(TICK);",
		"const RESPAWN_RETRY: [Duration; 4] = [Duration::from_secs(2), Duration::from_secs(5), Duration::from_secs(15), Duration::from_secs(60)];",
		"respawn_with(app, &RESPAWN_RETRY).await",
	} {
		if !strings.Contains(runtime, part) {
			t.Errorf("runtime.rs drifted: %s", part)
		}
	}
	loop := read("../../../../crates/am-base/src/background_loop.rs")
	if part := "const PANIC_RETRY: [Duration; 5] = [\n    Duration::from_secs(1),\n    Duration::from_secs(2),\n    Duration::from_secs(5),\n    Duration::from_secs(15),\n    Duration::from_secs(30),\n];"; !strings.Contains(loop, part) {
		t.Errorf("background_loop.rs drifted: %s", part)
	}
	sec := time.Second
	if controllerTick != 10*sec || currentReadRetry != 2*sec {
		t.Fatalf("tick=%v read retry=%v", controllerTick, currentReadRetry)
	}
	if want := []time.Duration{2 * sec, 5 * sec, 15 * sec, 60 * sec}; !reflect.DeepEqual(RespawnRetry, want) {
		t.Fatalf("RespawnRetry=%v", RespawnRetry)
	}
	if want := []time.Duration{sec, 2 * sec, 5 * sec, 15 * sec, 30 * sec}; !reflect.DeepEqual(panicRetry, want) {
		t.Fatalf("panicRetry=%v", panicRetry)
	}
	l := &Loop{}
	if l.tickEvery() != controllerTick || l.readRetryEvery() != currentReadRetry || !reflect.DeepEqual(l.panicDelays(), panicRetry) {
		t.Fatal("a Loop without test overrides must use the production timing")
	}
}

func TestASwitchWritesTheCooldownAndStoresTheGivenQuotaReset(t *testing.T) {
	e := newEnv(t)
	e.managerBot()
	w, _, _ := newSwitch(e)
	reset := "2999-02-03T04:05:06.000Z"
	before := time.Now()

	if ok, err := w.SwitchCandidate(e.ctx, "opus", "quota", &reset); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got := e.scalarString("SELECT quota_reset_at FROM supervisors"); got != reset {
		t.Fatalf("quota_reset_at=%q, want the reset time the caller passed", got)
	}
	until, err := time.Parse(time.RFC3339Nano, e.scalarString("SELECT cooldown_until FROM supervisors"))
	if err != nil {
		t.Fatalf("cooldown_until must be written: %v", err)
	}
	want := time.Duration(SwitchCooldownSecs) * time.Second
	if SwitchCooldownSecs != 30*60 || until.Before(before.Add(want-5*time.Second)) || until.After(time.Now().Add(want+5*time.Second)) {
		t.Fatalf("cooldown_until=%v, want about %v from now", until, want)
	}
	if got := e.scalarInt("SELECT fallback_tries FROM supervisors"); got != 1 {
		t.Fatalf("fallback_tries=%d", got)
	}

	e2 := newEnv(t)
	e2.managerBot()
	e2.exec("UPDATE supervisors SET quota_reset_at='2999-01-01T00:00:00.000Z'")
	w2, _, _ := newSwitch(e2)
	if ok, err := w2.SwitchCandidate(e2.ctx, "opus", "requested", nil); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got := e2.scalarInt("SELECT count(*) FROM supervisors WHERE quota_reset_at IS NULL"); got != 1 {
		t.Fatal("a switch without a reset time clears the stored one")
	}
}

func TestAnUnknownCandidateNameFallsBackToFable(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	e.exec("UPDATE supervisors SET active_model='opus'")
	w, p, _ := newSwitch(e)

	if ok, err := w.SwitchCandidate(e.ctx, "no-such-model", "requested", nil); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got := e.scalarString("SELECT active_model FROM supervisors"); got != "fable" {
		t.Fatalf("active_model=%s", got)
	}
	if len(p.recorded) != 1 || p.recorded[0] != bot+"|fable|"+e.scalarString("SELECT effort FROM supervisors") {
		t.Fatalf("recorded=%v", p.recorded)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got != "switched to fable: requested" {
		t.Fatalf("status_detail=%s", got)
	}
	if last := e.emits.all[len(e.emits.all)-1]; last["model"] != "fable" {
		t.Fatalf("emit=%v", last)
	}
}

func TestLivenessIsCheckedAgainBeforeTheRestart(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	e.run(bot, "running", "idle")
	w, p, _ := newSwitch(e)
	p.onApply = func() { e.exec("UPDATE runs SET agent_status='working' WHERE bot_id=?", bot) }

	if ok, err := w.SwitchCandidate(e.ctx, "opus", "quota", nil); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if p.applied != 1 || p.stops != 0 || len(p.starts) != 0 {
		t.Fatalf("a manager that became busy after the live attempt must not be restarted: %+v", p)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got != "switched to opus: quota" {
		t.Fatalf("status_detail=%s", got)
	}
	if last := e.emits.all[len(e.emits.all)-1]; last["restarted"] != false || last["applied_live"] != false {
		t.Fatalf("emit=%v", last)
	}
}

func TestAFailedRestartIsLeftToTheWatchdogAndAFailedStopDoesNotAbortIt(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	e.run(bot, "running", "idle")
	w, p, spawned := newSwitch(e)
	p.startErr = errors.New("start failed")

	if ok, err := w.SwitchCandidate(e.ctx, "opus", "quota", nil); !ok || err != nil {
		t.Fatalf("a failed restart still counts as switched: ok=%v err=%v", ok, err)
	}
	if p.stops != 1 || len(p.starts) != 1 {
		t.Fatalf("%+v", p)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got != "switched to opus: quota" {
		t.Fatalf("status_detail=%s", got)
	}
	if got := e.scalarString("SELECT active_model FROM supervisors"); got != "opus" {
		t.Fatalf("active_model=%s", got)
	}
	gen := e.scalarInt("SELECT generation FROM supervisors")
	if last := e.emits.all[len(e.emits.all)-1]; last["restarted"] != false || last["generation"] != gen {
		t.Fatalf("emit=%v", last)
	}
	if len(*spawned) != 1 || (*spawned)[0] != gen {
		t.Fatalf("spawned=%v", *spawned)
	}

	e2 := newEnv(t)
	bot2 := e2.managerBot()
	e2.run(bot2, "running", "idle")
	w2, p2, _ := newSwitch(e2)
	p2.stopErr = errors.New("stop failed")
	if ok, err := w2.SwitchCandidate(e2.ctx, "opus", "quota", nil); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if p2.stops != 1 || len(p2.starts) != 1 || p2.starts[0] != "switched to opus: quota（重啟套用）" {
		t.Fatalf("a failed stop must not abort the restart: %+v", p2)
	}
	if last := e2.emits.all[len(e2.emits.all)-1]; last["restarted"] != true {
		t.Fatalf("emit=%v", last)
	}
}
