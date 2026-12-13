package runtime

import (
	"context"
	"time"
)

func (r *Runtime) awaitSameRunHandover(ctx context.Context, key FullKey) {
	wait, cancel := context.WithTimeout(ctx, ShutdownJoinTimeout)
	defer cancel()
	for r.handingOver(key) {
		select {
		case <-wait.Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (r *Runtime) handingOver(key FullKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, rec := range r.controls {
		if k.BotID == key.BotID && k.RunID == key.RunID && k.TurnID != key.TurnID && !rec.ownerExited && !rec.joined.get().Pending() {
			return true
		}
	}
	return false
}
