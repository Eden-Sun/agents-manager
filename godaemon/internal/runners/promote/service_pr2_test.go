//go:build unix

package promote

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func pr2Rig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, true)
	r.s.Halting = func() bool { return true }
	r.s.Sleep = func(time.Duration) {}
	return r
}

func pr2Exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func pr2Refused(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("promote must fail at the injected site")
	}
}

func pr2IntentKept(t *testing.T, r *rig) {
	t.Helper()
	if len(r.f.abandoned) != 0 {
		t.Fatalf("intent must be left for recovery, abandoned=%v", r.f.abandoned)
	}
	if r.f.completed {
		t.Fatal("intent must not be completed on an interrupted promote")
	}
	if !pr2Exists(r.dest()) {
		t.Fatal("staged transcript copy must be kept for recovery")
	}
}

func pr2NewBotKept(t *testing.T, r *rig) {
	t.Helper()
	if len(r.f.deleted) != 0 || len(r.f.stoppedNew) != 0 {
		t.Fatalf("new bot must not be rolled back: deleted=%v stopped=%v", r.f.deleted, r.f.stoppedNew)
	}
}

func TestPR2ShutdownDuringCheckpointLeavesIntentAndCopy(t *testing.T) {
	r := pr2Rig(t)
	r.f.checkpointErr = errors.New("pr2 checkpoint boom")
	_, err := r.promote(Request{})
	pr2Refused(t, err)
	pr2IntentKept(t, r)
	if r.f.childStopped {
		t.Fatal("child must not be stopped when checkpoint fails")
	}
}

func TestPR2ShutdownDuringStopLeavesIntentAndCopy(t *testing.T) {
	r := pr2Rig(t)
	r.f.stopLockedErr = errors.New("pr2 stop boom")
	_, err := r.promote(Request{})
	pr2Refused(t, err)
	pr2IntentKept(t, r)
}

func TestPR2ShutdownDuringCreateLeavesIntentAndCopy(t *testing.T) {
	r := pr2Rig(t)
	r.f.createErr = errors.New("pr2 create boom")
	_, err := r.promote(Request{})
	pr2Refused(t, err)
	pr2IntentKept(t, r)
}

func TestPR2ShutdownDuringStartLeavesIntentCopyAndNewBot(t *testing.T) {
	r := pr2Rig(t)
	r.f.startErr = errors.New("pr2 start boom")
	_, err := r.promote(Request{})
	pr2Refused(t, err)
	pr2IntentKept(t, r)
	pr2NewBotKept(t, r)
	if r.f.retireCalls != 0 {
		t.Fatalf("retire must not run after a failed start, got %d", r.f.retireCalls)
	}
}

func TestPR2ShutdownDuringRetireLeavesIntentCopyAndNewBot(t *testing.T) {
	r := pr2Rig(t)
	r.f.retireFails = 99
	_, err := r.promote(Request{})
	pr2Refused(t, err)
	pr2IntentKept(t, r)
	pr2NewBotKept(t, r)
}

func TestPR2NoShutdownStillRecyclesAtCreate(t *testing.T) {
	r := newRig(t, true)
	r.s.Halting = func() bool { return false }
	r.s.Sleep = func(time.Duration) {}
	r.f.createErr = errors.New("pr2 create boom")
	_, err := r.promote(Request{})
	pr2Refused(t, err)
	if fmt.Sprint(r.f.abandoned) != "[create failed; rolled back]" {
		t.Fatalf("intent must be abandoned when not halting, abandoned=%v", r.f.abandoned)
	}
	if pr2Exists(r.dest()) {
		t.Fatal("staged copy must be undone when not halting")
	}
}
