package herdrrecovery

import (
	"errors"
	"testing"
)

func (f *fixture) twoBots() {
	f.bot("a")
	f.run("a")
	f.bot("b")
	f.run("b")
}

func TestAStaleFenceAtTheStartDoesNothing(t *testing.T) {
	f := newFixture(t)
	f.twoBots()
	f.auth.SetLive(LocalHost, fence.Generation+1)
	var guard Guard
	if report := f.recover(&guard); report != nil {
		t.Fatalf("report = %+v", report)
	}
	if len(f.lock.hosts) != 0 || len(f.restart.bots) != 0 || len(f.clock.slept) != 0 {
		t.Fatalf("nothing is locked, slept or restarted: lock=%v slept=%v restarted=%v", f.lock.hosts, f.clock.slept, f.restart.bots)
	}
}

func TestAFenceRetiredAtTheStartDoesNothing(t *testing.T) {
	f := newFixture(t)
	f.twoBots()
	f.auth.Retire(LocalHost)
	var guard Guard
	if report := f.recover(&guard); report != nil || len(f.restart.bots) != 0 {
		t.Fatalf("report = %+v restarted = %v", report, f.restart.bots)
	}
}

func TestAFenceCheckErrorStopsBeforeAnything(t *testing.T) {
	f := newFixture(t)
	f.twoBots()
	f.auth.SetErr(errors.New("authority down"))
	var guard Guard
	if report := f.recover(&guard); report != nil || len(f.restart.bots) != 0 || len(f.lock.hosts) != 0 {
		t.Fatalf("report = %+v restarted = %v", report, f.restart.bots)
	}
}

func TestAFenceThatGoesStaleDuringTheBackoffSkipsTheAttempt(t *testing.T) {
	f := newFixture(t)
	f.twoBots()
	f.clock.onSleep = func() { f.auth.SetLive(LocalHost, fence.Generation+1) }
	var guard Guard
	report := f.recover(&guard)
	if report == nil || report.Skipped == nil || *report.Skipped != SkipFenceStale {
		t.Fatalf("report = %+v", report)
	}
	if len(f.restart.bots) != 0 || len(report.Resumed) != 0 {
		t.Fatalf("no restart after a stale backoff: %v", f.restart.bots)
	}
	if len(guard.attempts) != 0 {
		t.Fatal("a skipped attempt does not count against the circuit")
	}
	if f.lock.unlock != 1 {
		t.Fatalf("the lock is released: %+v", f.lock)
	}
}

func TestAFenceThatGoesStaleBetweenRestartsStopsTheRest(t *testing.T) {
	f := newFixture(t)
	f.twoBots()
	f.restart.before = func(bot string) {
		if bot == "a" {
			f.auth.SetLive(LocalHost, fence.Generation+1)
		}
	}
	var guard Guard
	report := f.recover(&guard)
	if report == nil || report.Skipped == nil || *report.Skipped != SkipFenceStale {
		t.Fatalf("report = %+v", report)
	}
	if len(f.restart.bots) != 1 || f.restart.bots[0] != "a" {
		t.Fatalf("only the bot restarted before the fence moved: %v", f.restart.bots)
	}
	if len(report.Resumed) != 1 || report.Resumed[0].BotID != "a" || len(report.Failed) != 0 {
		t.Fatalf("resumed = %+v failed = %+v", report.Resumed, report.Failed)
	}
	if got := Detail(*report); got != "herdr 本機非預期重啟：頂層 bot 接回 1 顆（a），失敗 0 顆（無），遺失 child pane 0 個（無）。接回略過：host_fence_stale。" {
		t.Fatalf("detail = %s", got)
	}
}
