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
	if _, ok := latestSampleForTarget(prefix, t0.Add(2*time.Hour+10*time.Minute), targetReset, 45*time.Minute); ok {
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
