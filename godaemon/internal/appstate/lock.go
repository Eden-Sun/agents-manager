package appstate

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Mutex struct {
	sem chan struct{}
}

func NewMutex() *Mutex {
	return &Mutex{sem: make(chan struct{}, 1)}
}

func (m *Mutex) Lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	select {
	case m.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ports.NewPortErrorCause(ports.PortUnavailable, ctx.Err().Error(), ctx.Err())
	}
}

func (m *Mutex) TryLock() bool {
	select {
	case m.sem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (m *Mutex) Unlock() {
	<-m.sem
}
