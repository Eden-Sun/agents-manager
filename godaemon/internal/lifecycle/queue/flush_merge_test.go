package queue

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestQueuedPromptTextRewrittenBeforeClaimIsDelivered(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.s.beforeClaim = func(ports.BotID) {
		e.exec("UPDATE turns SET prompt_text='merged result text' WHERE id='q'")
	}
	e.flush()
	if e.f.typedCount() != 1 || e.f.typed[0] != "merged result text" {
		t.Fatalf("typed = %v, want the text rewritten before the claim", e.f.typed)
	}
}
