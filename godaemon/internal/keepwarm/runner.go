package keepwarm

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const TickEvery = 30 * time.Second

type Runner struct {
	clock    ports.Clock
	tasks    ports.BgTasks
	shutdown <-chan struct{}
	sweep    func(context.Context)

	mu       sync.Mutex
	sweeping bool
	last     *ports.MonoTime
}

func NewRunner(clock ports.Clock, tasks ports.BgTasks, shutdown <-chan struct{}, sweep func(context.Context)) *Runner {
	return &Runner{clock: clock, tasks: tasks, shutdown: shutdown, sweep: sweep}
}

func (r *Runner) Tick(ctx context.Context) {
	select {
	case <-r.shutdown:
		return
	default:
	}
	if !r.take() {
		return
	}
	r.tasks.Go(context.WithoutCancel(ctx), "primary keep warm", func(task context.Context) {
		defer r.release()
		r.sweep(task)
	})
}

func (r *Runner) take() bool {
	now := r.clock.MonoNow()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sweeping || (r.last != nil && now >= *r.last && now < after(*r.last, TickEvery)) {
		return false
	}
	r.sweeping, r.last = true, &now
	return true
}

func (r *Runner) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweeping = false
}
