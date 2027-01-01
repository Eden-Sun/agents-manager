package main

import (
	"math"
	"testing"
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

func TestBucketMatchesPool(t *testing.T) {
	if !bucketMatchesPool("", "five_hour") {
		t.Fatalf("empty bucket should match")
	}
	if !bucketMatchesPool("five_hour", "five_hour") {
		t.Fatalf("five_hour should match five_hour")
	}
	if bucketMatchesPool("five_hour", "seven_day") {
		t.Fatalf("five_hour should not match seven_day")
	}
	if !bucketMatchesPool("claude_gpt_weekly", "claude_gpt_seven_day") {
		t.Fatalf("claude_gpt_weekly should match claude_gpt_seven_day")
	}
	if !bucketMatchesPool("fable", "fable") {
		t.Fatalf("fable should match fable")
	}
}
