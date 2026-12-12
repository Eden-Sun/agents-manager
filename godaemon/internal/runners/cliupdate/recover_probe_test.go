package cliupdate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type probeStep struct {
	busy bool
	err  error
}

type scriptedProbe struct {
	*fakeRunner
	steps []probeStep
	rest  probeStep
}

func (p *scriptedProbe) InstallerBusy(_ context.Context, _, _ string, _ ports.HostFence) (bool, error) {
	step := p.rest
	if len(p.steps) > 0 {
		step, p.steps = p.steps[0], p.steps[1:]
	}
	return step.busy, step.err
}

func TestARecoveryProbeErrorIsRetriedAndTheLockWinsOnceFree(t *testing.T) {
	e := newCliEnv(t)
	e.codexBotWithNotice(t, "cx", pendingCodex("0.155.1", "0.157.0"))
	e.seedOrphan(t, "u-probe-free", "local", "codex", "0.157.0", localTarget())
	fake := &scriptedProbe{fakeRunner: newFakeRunner([]string{"codex-cli 0.157.0"}, nil),
		steps: []probeStep{{err: errors.New("lock probe unavailable")}}}
	out := e.svc.recoverRow(context.Background(), fake, e.scanRow(t, "u-probe-free"), time.Millisecond, 5*time.Second)
	if out["ok"] != true || out["recovered"] != true {
		t.Fatalf("the lock became free after one probe error, recovery must finish: %v", out)
	}
	if installs, _, _, _ := fake.counts(); installs != 0 {
		t.Fatalf("recovery reran the installer %d times", installs)
	}
}

func TestARecoveryProbeErrorDoesNotFreeABusyLock(t *testing.T) {
	e := newCliEnv(t)
	pending := pendingCodex("0.155.1", "0.157.0")
	_, run := e.codexBotWithNotice(t, "cx", pending)
	e.seedOrphan(t, "u-probe-busy", "local", "codex", "0.157.0", localTarget())
	fake := &scriptedProbe{fakeRunner: newFakeRunner([]string{"codex-cli 0.157.0"}, nil),
		steps: []probeStep{{err: errors.New("lock probe unavailable")}}, rest: probeStep{busy: true}}
	out := e.svc.recoverRow(context.Background(), fake, e.scanRow(t, "u-probe-busy"), time.Millisecond, 200*time.Millisecond)
	if out["ok"] == true || out["reason"] != "interrupted" {
		t.Fatalf("a probe error must not free a lock that stays busy: %v", out)
	}
	if _, _, reads, _ := fake.counts(); reads != 0 {
		t.Fatalf("the version was read %d times while the lock was still busy", reads)
	}
	if n := e.noticeOf(t, run); n == nil || *n != pending {
		t.Fatalf("notice moved while the lock was busy: %v", n)
	}
}
