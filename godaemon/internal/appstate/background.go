package appstate

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var panicRetryDelays = []time.Duration{
	time.Second,
	2 * time.Second,
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
}

type Background struct {
	root          context.Context
	cancel        context.CancelFunc
	restartDelays []time.Duration

	mu      sync.Mutex
	nextID  uint64
	running map[uint64]string
	idle    chan struct{}
}

func NewBackground() *Background {
	root, cancel := context.WithCancel(context.Background())
	idle := make(chan struct{})
	close(idle)
	return &Background{
		root:          root,
		cancel:        cancel,
		restartDelays: panicRetryDelays,
		running:       make(map[uint64]string),
		idle:          idle,
	}
}

func (b *Background) PortMode() ports.Mode { return ports.ModeLive }

func (b *Background) Go(ctx context.Context, name string, fn func(context.Context)) {
	id := b.register(name)
	task, cancel := context.WithCancel(b.root)
	stop := context.AfterFunc(ctx, cancel)
	go func() {
		defer b.unregister(id)
		defer stop()
		defer cancel()
		defer recoverTask(name)
		fn(task)
	}()
}

func (b *Background) SpawnRestartable(name string, factory func(context.Context)) {
	b.SpawnRestartableContext(b.root, name, factory)
}

func (b *Background) SpawnRestartableContext(ctx context.Context, name string, factory func(context.Context)) {
	if b.root.Err() != nil || ctx.Err() != nil {
		return
	}
	b.Go(ctx, name, func(task context.Context) {
		b.restartLoop(task, name, factory)
	})
}

func (b *Background) Wait() {
	for {
		b.mu.Lock()
		if len(b.running) == 0 {
			b.mu.Unlock()
			return
		}
		idle := b.idle
		b.mu.Unlock()
		<-idle
	}
}

func (b *Background) WaitFor(d time.Duration) []string {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		b.mu.Lock()
		if len(b.running) == 0 {
			b.mu.Unlock()
			return nil
		}
		idle := b.idle
		b.mu.Unlock()
		select {
		case <-idle:
		case <-t.C:
			return b.Unfinished()
		}
	}
}

func (b *Background) Unfinished() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	names := make([]string, 0, len(b.running))
	for _, name := range b.running {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (b *Background) Shutdown() <-chan struct{} {
	return b.root.Done()
}

func (b *Background) Stop() {
	b.cancel()
}

func (b *Background) register(name string) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.running) == 0 {
		b.idle = make(chan struct{})
	}
	b.nextID++
	b.running[b.nextID] = name
	return b.nextID
}

func (b *Background) unregister(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.running, id)
	if len(b.running) == 0 {
		close(b.idle)
	}
}

func (b *Background) restartLoop(ctx context.Context, name string, factory func(context.Context)) {
	for failures := 0; ctx.Err() == nil; failures++ {
		if !runGuarded(ctx, name, factory) {
			return
		}
		delay := b.restartDelays[min(failures, len(b.restartDelays)-1)]
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func runGuarded(ctx context.Context, name string, fn func(context.Context)) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			slog.Error("background loop panicked; restarting", "loop", name, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	fn(ctx)
	return false
}

func recoverTask(name string) {
	if r := recover(); r != nil {
		slog.Error("background task panicked", "task", name, "panic", r, "stack", string(debug.Stack()))
	}
}
