package responder

import (
	"testing"
	"time"
)

func TestStartSpawnsControllerWhenBootstrapPromptHangs(t *testing.T) {
	e := newEnv(t)
	e.lc.promptBlock = true
	e.d.StartTimeout = 100 * time.Millisecond
	started := time.Now()
	if err := Start(e.ctx, e.d, nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("Start did not return promptly after the bootstrap prompt deadline")
	}
	if len(e.lc.starts) != 1 || len(e.lc.spawned) != 1 {
		t.Fatalf("starts = %v spawned = %v, want one start and one spawn", e.lc.starts, e.lc.spawned)
	}
}
