package deps

import (
	"context"
	"errors"
	"testing"
)

func TestEmitAfterCommitEmitsOnceConfigured(t *testing.T) {
	hits := 0
	SetEmitter(&Emitter{Local: func(_ context.Context, kind string, _ any) error {
		if kind == "draft_updated" {
			hits++
		}
		return nil
	}})
	defer SetEmitter(nil)
	fn := EmitAfterCommit("draft_updated", map[string]any{"key": "bot:b1"})
	if hits != 0 {
		t.Fatal("building the action must not emit; only running it after commit does")
	}
	fn()
	if hits != 1 {
		t.Fatalf("after-commit action hits = %d, want 1", hits)
	}
}

func TestEmitAfterCommitDoesNotPanicWhenUnconfiguredOrFailing(t *testing.T) {
	SetEmitter(nil)
	EmitAfterCommit("bot_read", nil)()
	SetEmitter(&Emitter{Local: func(context.Context, string, any) error { return errors.New("down") }})
	defer SetEmitter(nil)
	EmitAfterCommit("bot_read", nil)()
	SetEmitter(&Emitter{})
	EmitAfterCommit("bot_read", nil)()
}
