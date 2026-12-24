package controller

import (
	"context"
	"testing"
)

func TestAStaleGenerationNeverTakesTheLatchFromALiveController(t *testing.T) {
	r := newRtEnv(t)
	gen := r.generation()
	ctx, cancel := context.WithCancel(r.ctx)
	if !r.rt.Spawn(ctx, gen) {
		t.Fatal("the current generation spawns")
	}
	if r.rt.Spawn(ctx, gen-1) || r.rt.LiveGeneration() != gen {
		t.Fatalf("a stale spawn took the latch: live=%d want %d", r.rt.LiveGeneration(), gen)
	}
	cancel()
	r.rt.Wait()
	if r.rt.LiveGeneration() != -1 {
		t.Fatal("latch released on exit")
	}
}
