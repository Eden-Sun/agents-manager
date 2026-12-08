package appstate

import (
	"context"

	"golang.org/x/sync/errgroup"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Background struct {
	root   context.Context
	cancel context.CancelFunc
	group  errgroup.Group
}

func NewBackground() *Background {
	root, cancel := context.WithCancel(context.Background())
	return &Background{root: root, cancel: cancel}
}

func (b *Background) PortMode() ports.Mode { return ports.ModeLive }

func (b *Background) Go(ctx context.Context, _ string, fn func(context.Context)) {
	task, cancel := context.WithCancel(b.root)
	stop := context.AfterFunc(ctx, cancel)
	b.group.Go(func() error {
		defer stop()
		defer cancel()
		fn(task)
		return nil
	})
}

func (b *Background) Wait() {
	_ = b.group.Wait()
}

func (b *Background) Shutdown() <-chan struct{} {
	return b.root.Done()
}

func (b *Background) Stop() {
	b.cancel()
}
