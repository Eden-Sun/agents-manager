package appstate

import (
	"context"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Startup struct {
	mu    sync.Mutex
	ready bool
	ch    chan struct{}
}

func NewStartup() *Startup {
	ch := make(chan struct{})
	close(ch)
	return &Startup{ready: true, ch: ch}
}

func (s *Startup) IsReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

func (s *Startup) SetReady(ready bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ready == s.ready {
		return
	}
	s.ready = ready
	if ready {
		close(s.ch)
	} else {
		s.ch = make(chan struct{})
	}
}

func (s *Startup) WaitReady(ctx context.Context) error {
	s.mu.Lock()
	ch := s.ch
	s.mu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ports.NewPortErrorCause(ports.PortUnavailable, ctx.Err().Error(), ctx.Err())
	}
}
