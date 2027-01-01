package main

import (
	"math"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota/forecast"
)

func TestWilson95Bounds(t *testing.T) {
	lo, hi := wilson95(0, 0)
	if lo != 0 || hi != 0 {
		t.Fatalf("expected 0,0 for n=0, got %v,%v", lo, hi)
	}
	lo, hi = wilson95(0, 100)
	if lo != 0 || hi < 0.03 || hi > 0.045 {
		t.Fatalf("expected ~[0, 0.037] for 0/100, got [%v, %v]", lo, hi)
	}
	lo, hi = wilson95(5, 10)
	if math.Abs(lo-0.2366) > 0.01 || math.Abs(hi-0.7634) > 0.01 {
		t.Fatalf("unexpected CI for 5/10: [%v, %v]", lo, hi)
	}
}

func TestBucketMatchesPoolAndHitCounting(t *testing.T) {
	if bucketMatchesPool("", "five_hour") {
		t.Fatalf("unbucketed hit must not match five_hour blindly")
	}
	if !bucketMatchesPool("five_hour", "five_hour") {
		t.Fatalf("five_hour should match five_hour")
	}
	if bucketMatchesPool("seven_day", "five_hour") || bucketMatchesPool("claude_gpt_weekly", "claude_gpt_five_hour") {
		t.Fatalf("weekly bucket must never match 5h pool")
	}

	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	w := forecast.Window{ResetsAt: t0.Add(5 * time.Hour), FirstAt: t0, LastAt: t0.Add(4*time.Hour + 50*time.Minute), MaxUsed: 50}
	hits := []limitHitEvent{
		{ID: 1, At: t0.Add(-2 * time.Minute), Bucket: "five_hour"},
		{ID: 2, At: t0.Add(2 * time.Hour), Bucket: "five_hour"},
		{ID: 3, At: t0.Add(3 * time.Hour), Bucket: "seven_day"},
	}
	used := map[int]bool{}
	conf, unc := matchWindowHitOnce(hits, used, w, forecast.LogicalFiveHour, 5*time.Hour)
	if !conf || unc {
		t.Fatalf("expected confirmed=true uncertain=false, got %v %v", conf, unc)
	}
	if used[1] {
		t.Fatalf("hit before winStart must not match (no 5m margin)")
	}
	if !used[2] {
		t.Fatalf("hit inside window should be marked used")
	}
	conf2, _ := matchWindowHitOnce(hits, used, w, forecast.LogicalFiveHour, 5*time.Hour)
	if conf2 {
		t.Fatalf("same hit must not be counted twice")
	}

	unbucketed := []limitHitEvent{{ID: 4, At: t0.Add(2 * time.Hour), Bucket: ""}}
	confU, uncU := matchWindowHitOnce(unbucketed, map[int]bool{}, w, forecast.LogicalFiveHour, 5*time.Hour)
	if confU || !uncU {
		t.Fatalf("unbucketed hit on non-99%% window should be uncertain, got conf=%v unc=%v", confU, uncU)
	}
}

func TestTargetWindowMatchAndHoldoutOrder(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	targetReset := t0.Add(5 * time.Hour)
	wrongReset := t0.Add(10 * time.Hour)
	prefix := []forecast.Sample{
		{At: t0.Add(2 * time.Hour), Used: 40, ResetsAt: wrongReset, Source: "local"},
	}
	if _, ok := latestSampleForTarget(prefix, t0.Add(2*time.Hour+10*time.Minute), targetReset, 5*time.Hour); ok {
		t.Fatalf("reading from wrong window must not be scored for target window")
	}

	methods := []forecast.Method{forecast.MethodHand, forecast.MethodBurstP75, forecast.MethodBurstP90}
	totals := map[forecast.Method]evalStats{
		forecast.MethodHand:     {Ample: 20, AmpleRanOut: 1, Short: 5, ShortDidNot: 1},
		forecast.MethodBurstP75: {Ample: 18, AmpleRanOut: 1, Short: 6, ShortDidNot: 2},
		forecast.MethodBurstP90: {Ample: 12, AmpleRanOut: 1, Short: 10, ShortDidNot: 5},
	}
	chosen, tooSmall := chooseHoldoutMethod(methods, totals)
	if chosen != forecast.MethodHand {
		t.Fatalf("tie on ample_ran_out should pick fewest false short / simplest (hand), got %s", chosen)
	}
	if !tooSmall {
		t.Fatalf("ample<30 fold should report tooSmall=true")
	}
}

func TestStaleReadingOfRightWindowIsNotWrongWindow(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	targetReset := t0.Add(5 * time.Hour)
	prefix := []forecast.Sample{
		{At: t0.Add(1 * time.Hour), Used: 30, ResetsAt: targetReset, Source: "local"},
	}
	tScore := t0.Add(2*time.Hour + 30*time.Minute)
	got, ok := latestSampleForTarget(prefix, tScore, targetReset, 5*time.Hour)
	if !ok {
		t.Fatalf("stale reading of right window must still match target window (so Evaluate scores it as unknown)")
	}
	if got.Used != 30 {
		t.Fatalf("expected used=30, got %v", got.Used)
	}
}

func TestInferHitBucketFromCodexAndAgyText(t *testing.T) {
	atUTC := time.Date(2026, 12, 27, 6, 1, 56, 0, time.UTC)
	b1, _ := inferHitBucket("codex", "codex", "ERROR: You’ve hit your usage limit. ... or try again at 6:35 AM.", atUTC, nil)
	if b1 != "five_hour" {
		t.Fatalf("expected five_hour for 6:01Z -> 6:35 AM, got %q", b1)
	}

	atLocal := time.Date(2026, 12, 30, 16, 55, 11, 0, time.UTC)
	b2, _ := inferHitBucket("codex", "codex", "ERROR: You’ve hit your usage limit. ... or try again at 1:26 AM.", atLocal, nil)
	if b2 != "five_hour" {
		t.Fatalf("expected five_hour for 16:55Z (00:55+8) -> 1:26 AM (+8), got %q", b2)
	}

	atAgy := time.Date(2026, 12, 28, 22, 33, 59, 0, time.UTC)
	b3, _ := inferHitBucket("agy", "agy", "Third-party quota reached. Resets in 149h2m57s.", atAgy, nil)
	if b3 != "claude_gpt_weekly" {
		t.Fatalf("expected claude_gpt_weekly, got %q", b3)
	}

	b4, _ := inferHitBucket("agy", "agy", "Individual quota reached. Resets in 1h5m32s.", atAgy, nil)
	if b4 != "gemini" {
		t.Fatalf("expected gemini, got %q", b4)
	}
}
