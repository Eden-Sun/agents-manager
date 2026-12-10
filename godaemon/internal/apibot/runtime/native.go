package runtime

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var ErrNativeNotReady = errors.New("api native lifecycle is missing a dependency")

type BotStopper interface {
	StopBotLocked(ctx context.Context, guard ports.BotLockGuard) (bool, error)
}

type NativeHooks struct {
	LockPending    func(bot string)
	RetireLostAck  func(session string) bool
	PendingLostAck func(crid string) bool
}

type NativeDeps struct {
	Runtime   *Runtime
	Store     *db.CoreStore
	Locks     ports.BotLock
	Stopper   BotStopper
	Preflight StartPreflight
	Hooks     NativeHooks
	Prompt    PromptDeps
}

type Native struct {
	deps NativeDeps
	wg   sync.WaitGroup
}

func NewNative(d NativeDeps) (*Native, error) {
	if d.Runtime == nil || d.Store == nil || d.Locks == nil || d.Stopper == nil || d.Preflight == nil {
		return nil, ErrNativeNotReady
	}
	return &Native{deps: d}, nil
}

func (n *Native) ready() bool { return n != nil && n.deps.Runtime != nil }

func (n *Native) Close() { n.wg.Wait() }

func detached[T any](n *Native, ctx context.Context, unconfirmed T, body func(context.Context) T) T {
	out := make(chan T, 1)
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		defer func() {
			if recover() != nil {
				slog.Error("api native lifecycle owner panicked")
				out <- unconfirmed
			}
		}()
		out <- body(context.WithoutCancel(ctx))
	}()
	select {
	case v := <-out:
		return v
	case <-ctx.Done():
		return unconfirmed
	}
}

func (n *Native) acquire(ctx context.Context, bot string) (ports.BotLockGuard, error) {
	rt := n.deps.Runtime
	if g, ok := n.deps.Locks.TryLockBot(bot); ok {
		if rt.ShuttingDown() {
			g.Unlock()
			return nil, RetireBusy
		}
		return g, nil
	}
	if n.deps.Hooks.LockPending != nil {
		n.deps.Hooks.LockPending(bot)
	}
	lockCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(rt.shutdown, cancel)
	defer stop()
	g, err := n.deps.Locks.LockBot(lockCtx, bot)
	if err != nil {
		return nil, RetireBusy
	}
	if rt.ShuttingDown() {
		g.Unlock()
		return nil, RetireBusy
	}
	return g, nil
}
