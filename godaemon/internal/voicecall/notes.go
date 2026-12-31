package voicecall

import (
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type noteQueue struct {
	mu   sync.Mutex
	todo []func()
	busy chan struct{}
}

func (q *noteQueue) add(note func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.todo = append(q.todo, note)
	if q.busy == nil {
		q.busy = make(chan struct{})
		spawn("voice call record", q.drain)
	}
}

func (q *noteQueue) drain() {
	for {
		q.mu.Lock()
		if len(q.todo) == 0 {
			close(q.busy)
			q.busy = nil
			q.mu.Unlock()
			return
		}
		note := q.todo[0]
		q.todo = q.todo[1:]
		q.mu.Unlock()
		func() {
			defer gosafe.Recover("voice call record")
			note()
		}()
	}
}

func (q *noteQueue) flush() {
	q.mu.Lock()
	busy := q.busy
	q.mu.Unlock()
	if busy != nil {
		<-busy
	}
}
