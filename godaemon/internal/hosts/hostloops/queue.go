package hostloops

import (
	"context"
	"slices"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type jobQueue struct {
	mu      sync.Mutex
	queue   []string
	wake    chan struct{}
	stopped bool
	jobs    sync.WaitGroup
}

func newJobQueue() *jobQueue { return &jobQueue{wake: make(chan struct{}, 1)} }

func (q *jobQueue) push(host string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped || slices.Contains(q.queue, host) {
		return
	}
	q.queue = append(q.queue, host)
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *jobQueue) take() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.queue
	q.queue = nil
	return out
}

func (q *jobQueue) stop() {
	q.mu.Lock()
	q.stopped = true
	q.queue = nil
	q.mu.Unlock()
	q.jobs.Wait()
}

func (q *jobQueue) start(ctx context.Context, host string, fn func(context.Context, string)) {
	q.jobs.Add(1)
	go func() {
		defer gosafe.Recover("hostloops.jobQueue.start")
		defer q.jobs.Done()
		fn(ctx, host)
	}()
}
