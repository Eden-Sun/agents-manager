package supapi

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

type failingRestartPorts struct {
	*fakeSwitchPorts
	stopErr  error
	startErr error
}

func (f *failingRestartPorts) StopBot(ctx context.Context, botID string) error {
	_ = f.fakeSwitchPorts.StopBot(ctx, botID)
	return f.stopErr
}

func (f *failingRestartPorts) StartManager(ctx context.Context, note string) error {
	_ = f.fakeSwitchPorts.StartManager(ctx, note)
	return f.startErr
}

func TestASwitchWritesTheCooldownResetAtAndClearsAnExpiredFallbackBudget(t *testing.T) {
	e := newEnv(t)
	e.managerBot()
	w, _, _ := newSwitch(e)
	e.exec("UPDATE supervisors SET fallback_tries=1, cooldown_until='2020-01-01T00:00:00Z'")
	reset := "2999-01-01T00:00:00.000Z"

	if ok, err := w.SwitchCandidate(e.ctx, "opus", "quota", &reset); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	cooldown := e.scalarString("SELECT cooldown_until FROM supervisors")
	if responder.Past(cooldown) {
		t.Fatalf("cooldown_until must be pushed into the future: %s", cooldown)
	}
	if got := e.scalarString("SELECT quota_reset_at FROM supervisors"); got != reset {
		t.Fatalf("quota_reset_at=%s", got)
	}
	if got := e.scalarInt("SELECT fallback_tries FROM supervisors"); got != 1 {
		t.Fatalf("an expired cooldown resets fallback_tries before this switch counts as one; got %d", got)
	}
}

func TestAnUnknownCandidateFallsBackToFable(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	w, p, _ := newSwitch(e)
	e.exec("UPDATE supervisors SET active_model='opus'")

	if ok, err := w.SwitchCandidate(e.ctx, "mystery-model", "requested", nil); !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got := e.scalarString("SELECT active_model FROM supervisors"); got != "fable" {
		t.Fatalf("active_model=%s", got)
	}
	if len(p.recorded) != 1 || p.recorded[0][:len(bot)] != bot {
		t.Fatalf("recorded=%v", p.recorded)
	}
}

func TestARestartFailureLeavesItToTheWatchdogAndAStopFailureDoesNotAbort(t *testing.T) {
	e := newEnv(t)
	bot := e.managerBot()
	e.run(bot, "running", "idle")
	w, base, spawned := newSwitch(e)
	ports := &failingRestartPorts{fakeSwitchPorts: base, stopErr: errors.New("stop failed"), startErr: errors.New("start failed")}
	w.Ports = ports

	ok, err := w.SwitchCandidate(e.ctx, "opus", "quota", nil)
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if base.stops != 1 || len(base.starts) != 1 {
		t.Fatalf("a failed stop still goes on to start: %+v", base)
	}
	if got := e.scalarString("SELECT status_detail FROM supervisors"); got != "switched to opus: quota" {
		t.Fatalf("a failed restart falls back to the plain switched note: %s", got)
	}
	last := e.emits.all[len(e.emits.all)-1]
	if last["restarted"] != false {
		t.Fatalf("emit=%v", last)
	}
	if len(*spawned) != 1 {
		t.Fatalf("spawned=%v", *spawned)
	}
}
