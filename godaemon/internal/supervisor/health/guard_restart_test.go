package health

import (
	"context"
	"testing"
	"time"
)

func TestGuardPendingIncidentSurvivesADaemonRestartUntilTheHostReportsAgain(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	th := testThresholds()
	seedBot(t, s, "b1", "worker", 0)
	seedRun(t, s, "r1", "b1", "running", "idle", "2026-12-18T00:00:00Z")
	reported := map[string]bool{"m4p": true}
	src := observeSources(time.Now())
	src.GuardReported = func(h string) bool { return reported[h] }
	src.GuardPending = []GuardPending{{Host: "m4p", BotID: "b1", BotName: "worker", Kind: "claude", RunID: "r1"}}
	openCount := func() int64 {
		return countRows(t, s, "SELECT COUNT(*) FROM supervisor_incidents WHERE kind=? AND status='open'", KindRemoteGuardPending)
	}
	Sweep(ctx, s, src, th, &Detector{}, t.TempDir(), 0, func(string, map[string]any) {})
	if openCount() != 1 {
		t.Fatal("pending restart must open an incident")
	}

	reported = map[string]bool{}
	src.GuardPending = nil
	det := &Detector{}
	Sweep(ctx, s, src, th, det, t.TempDir(), 0, func(string, map[string]any) {})
	Sweep(ctx, s, src, th, det, t.TempDir(), 0, func(string, map[string]any) {})
	if openCount() != 1 {
		t.Fatal("an empty snapshot before the host reported must not resolve the incident")
	}
	if n := countRows(t, s, "SELECT COUNT(*) FROM supervisor_incidents WHERE kind=?", KindRemoteGuardPending); n != 1 {
		t.Fatalf("no new incident row may be created across the restart: %d", n)
	}

	execSQL(t, s, "UPDATE runs SET state='stopped' WHERE id='r1'")
	Sweep(ctx, s, src, th, det, t.TempDir(), 0, func(string, map[string]any) {})
	if openCount() != 0 {
		t.Fatal("once the bot has no running run the incident resolves even before the host reports")
	}
}

func TestGuardPendingIncidentResolvesWhenTheHostReportsNoPending(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	th := testThresholds()
	seedBot(t, s, "b1", "worker", 0)
	seedRun(t, s, "r1", "b1", "running", "idle", "2026-12-18T00:00:00Z")
	src := observeSources(time.Now())
	src.GuardReported = func(string) bool { return true }
	src.GuardPending = []GuardPending{{Host: "m4p", BotID: "b1", RunID: "r1"}}
	det := &Detector{}
	Sweep(ctx, s, src, th, det, t.TempDir(), 0, func(string, map[string]any) {})
	src.GuardPending = nil
	Sweep(ctx, s, src, th, det, t.TempDir(), 0, func(string, map[string]any) {})
	if n := countRows(t, s, "SELECT COUNT(*) FROM supervisor_incidents WHERE kind=? AND status='open'", KindRemoteGuardPending); n != 0 {
		t.Fatalf("a reported host without pending bots resolves the incident: %d open", n)
	}
}
