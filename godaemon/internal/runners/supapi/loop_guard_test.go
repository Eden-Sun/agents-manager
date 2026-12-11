package supapi

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func TestTheFirstControllerTickFiresImmediately(t *testing.T) {
	e := newEnv(t)
	l, ctl, _ := newLoop(t, e)
	l.tick = time.Hour
	const gen = 7_300_060
	e.setGeneration(gen)
	l.Spawn(gen)
	eventually(t, "the first tick must not wait a whole period", func() bool { _, n, _, _ := ctl.snapshot(); return n >= 1 })
}

type manualAfter struct {
	asks chan time.Duration
	fire chan time.Time
}

func newManualAfter() *manualAfter {
	return &manualAfter{asks: make(chan time.Duration, 16), fire: make(chan time.Time)}
}

func (m *manualAfter) after(d time.Duration) <-chan time.Time {
	m.asks <- d
	return m.fire
}

func recvWithin[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal(what)
		var zero T
		return zero
	}
}

func sendWithin[T any](t *testing.T, ch chan<- T, v T, what string) {
	t.Helper()
	select {
	case ch <- v:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

func TestARetiringOldGenerationDoesNotClearTheNewGenerationsLatch(t *testing.T) {
	e := newEnv(t)
	l, ctl, _ := newLoop(t, e)
	l.tick = time.Hour
	const gen = 7_300_070
	e.setGeneration(gen)
	retired := make(chan int64, 4)
	l.retired = func(g int64) { retired <- g }
	releaseNew := make(chan struct{})
	l.enter = func(g int64) {
		if g == gen+1 {
			<-releaseNew
		}
	}
	defer close(releaseNew)

	l.Spawn(gen)
	eventually(t, "old generation ran its first tick", func() bool { _, n, _, _ := ctl.snapshot(); return n >= 1 })
	l.Spawn(gen + 1)
	e.setGeneration(gen + 1)
	l.Turns.Send(eventbus.TurnEvent{BotID: "b-worker", TurnID: "t-wake", Status: "running"})

	if g := recvWithin(t, retired, "the old generation must retire after the generation changed"); g != gen {
		t.Fatalf("retired generation %d", g)
	}
	if got := LiveGeneration.Load(); got != gen+1 {
		t.Fatalf("the retiring old loop must only clear its own latch: live=%d", got)
	}
}

func hiddenRetry(t *testing.T, e *env, l *Loop, delays []time.Duration) (*manualAfter, chan struct{}) {
	t.Helper()
	m := newManualAfter()
	l.after = m.after
	ended := make(chan struct{}, 1)
	l.retryEnded = func() { ended <- struct{}{} }
	e.hideSupervisors()
	l.RespawnWith(e.ctx, delays)
	return m, ended
}

func TestTheStartupRetryStartsNothingWhenTheRowHasNoManager(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	e.setGeneration(7_300_080)
	m, ended := hiddenRetry(t, e, l, []time.Duration{10 * time.Millisecond})

	recvWithin(t, m.asks, "the retry must wait before re-reading")
	e.unhideSupervisors()
	sendWithin(t, m.fire, time.Time{}, "the retry must be waiting on its timer")
	recvWithin(t, ended, "the retry must finish once the row is readable")
	if got := LiveGeneration.Load(); got != -1 {
		t.Fatalf("no manager bot on the retry path: nothing to run, live=%d", got)
	}
}

func TestTheStartupRetryWalksTheScheduleAndKeepsRetryingAfterAFailure(t *testing.T) {
	e := newEnv(t)
	l, _, _ := newLoop(t, e)
	const gen = 7_300_090
	e.exec("UPDATE supervisors SET bot_id='b-boot', generation=? WHERE id=?", gen, store.SupervisorID)
	delays := []time.Duration{2 * time.Second, 5 * time.Second, time.Minute}
	m, ended := hiddenRetry(t, e, l, delays)

	want := []time.Duration{delays[0], delays[1], delays[2], delays[2]}
	for i, d := range want {
		if got := recvWithin(t, m.asks, "the retry must keep waiting after a failed read"); got != d {
			t.Fatalf("attempt %d waited %v, want %v", i, got, d)
		}
		if i == len(want)-1 {
			e.unhideSupervisors()
		}
		sendWithin(t, m.fire, time.Time{}, "the retry must be waiting on its timer")
	}
	recvWithin(t, ended, "the retry must finish once the row is readable")
	if got := LiveGeneration.Load(); got != gen {
		t.Fatalf("the controller starts after a late successful read: live=%d", got)
	}
}

type busyOnApplyPorts struct {
	*fakeSwitchPorts
	onApply func()
}

func (b *busyOnApplyPorts) ApplyLiveSetting(ctx context.Context, botID string, keys []string) bool {
	ok := b.fakeSwitchPorts.ApplyLiveSetting(ctx, botID, keys)
	b.onApply()
	return ok
}

func TestARestartRechecksLivenessAndSkipsAManagerThatWentBusy(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	e.run(bot, "running", "idle")
	w, base, _ := newSwitch(e)
	w.Ports = &busyOnApplyPorts{fakeSwitchPorts: base, onApply: func() { e.exec("UPDATE runs SET agent_status='working'") }}

	ok, err := w.SwitchCandidate(e.ctx, "opus", "quota", nil)
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if base.stops != 0 || len(base.starts) != 0 {
		t.Fatalf("a manager that went busy is not restarted: %+v", base)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got != "switched to opus: quota" {
		t.Fatalf("status_detail=%s", got)
	}
}
