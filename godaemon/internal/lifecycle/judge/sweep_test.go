package judge

import (
	"fmt"
	"testing"
	"time"
)

func TestASweepRoundTakesAtMostTenAndSkipsTurnsSeenInTheCooldown(t *testing.T) {
	w := NewSweeper(nil)
	var cands []Stuck
	for i := 0; i < 12; i++ {
		cands = append(cands, Stuck{TurnID: fmt.Sprintf("turn-%02d", i)})
	}
	t0 := time.Unix(1_000_000, 0)
	first := w.pick(cands, t0)
	if len(first) != SweepMaxPerRound || first[0].TurnID != "turn-00" {
		t.Fatalf("round 1 = %d turns, first %q", len(first), first[0].TurnID)
	}
	second := w.pick(cands, t0.Add(time.Second))
	if len(second) != 2 || second[0].TurnID != "turn-10" {
		t.Fatalf("round 2 = %+v, want the two left over", second)
	}
	if got := w.pick(cands, t0.Add(SweepSeenCooldown-time.Second)); len(got) != 0 {
		t.Fatalf("inside cooldown = %d turns, want 0", len(got))
	}
	if got := w.pick(cands, t0.Add(SweepSeenCooldown)); len(got) != SweepMaxPerRound {
		t.Fatalf("after cooldown = %d turns, want 10 again", len(got))
	}
}

func TestSweepIsSingleFlight(t *testing.T) {
	w := NewSweeper(nil)
	if !w.busy.CompareAndSwap(false, true) {
		t.Fatal("fresh sweeper should be idle")
	}
	if w.busy.CompareAndSwap(false, true) {
		t.Fatal("second round must not start while one is running")
	}
	w.busy.Store(false)
}
