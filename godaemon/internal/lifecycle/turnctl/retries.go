package turnctl

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Retries struct {
	mu     sync.Mutex
	active map[ports.BotID]bool
}

func (r *Retries) Schedule(tasks ports.BgTasks, clock ports.Clock, name string, bot ports.BotID, pending func() bool, settle func(context.Context, ports.BotID) error) {
	r.mu.Lock()
	if r.active[bot] {
		r.mu.Unlock()
		return
	}
	if r.active == nil {
		r.active = make(map[ports.BotID]bool)
	}
	r.active[bot] = true
	r.mu.Unlock()
	tasks.Go(context.Background(), name, func(ctx context.Context) {
		delays := [...]time.Duration{1, 2, 4, 8, 15, 30, 60, 120}
		for i := 0; ; i = min(i+1, len(delays)-1) {
			err := clock.Sleep(ctx, delays[i]*time.Second)
			r.mu.Lock()
			if err != nil || ctx.Err() != nil || !pending() {
				delete(r.active, bot)
				r.mu.Unlock()
				return
			}
			r.mu.Unlock()
			_ = settle(ctx, bot)
		}
	})
}
