package relay

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type gatedNotice struct {
	inner *noticeQueue
	calls atomic.Int32
}

func (g *gatedNotice) PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, crid string, relayFrom *string, class ports.QueueClass) (ports.PromptOut, error) {
	if g.calls.Add(1) == 1 {
		deadline := time.Now().Add(200 * time.Millisecond)
		for g.calls.Load() < 2 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	return g.inner.PromptRelayedQueueable(ctx, botID, text, crid, relayFrom, class)
}

func TestChildDoneSimultaneousNotifyPostsOneNotice(t *testing.T) {
	for round := 0; round < 25; round++ {
		f := newCD(t, "hook", "completed")
		gate := &gatedNotice{inner: f.q}
		f.deps.Turns = gate
		turn := f.cturn
		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs <- f.deps.NotifyTurn(f.ctx, turn)
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: notify: %v", round, err)
			}
		}
		if got := gate.calls.Load(); got != 1 {
			t.Fatalf("round %d: notice attempts = %d, want 1", round, got)
		}
		if n := f.notices(); n != 1 {
			t.Fatalf("round %d: notices = %d, want 1", round, n)
		}
	}
}
