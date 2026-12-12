package core

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

var detachSeq atomic.Uint64

func panicText(id uint64, p any) string {
	var msg string
	switch v := p.(type) {
	case string:
		msg = v
	case error:
		msg = v.Error()
	default:
		return fmt.Sprintf("task %d panicked", id)
	}
	shown, ok := rustDebug(msg)
	if !ok {
		return fmt.Sprintf("task %d panicked", id)
	}
	return fmt.Sprintf("task %d panicked with message %s", id, shown)
}

func detach(ctx context.Context, tasks ports.BgTasks, key string, work func(context.Context) (map[string]any, error)) (map[string]any, error) {
	type result struct {
		out map[string]any
		err error
	}
	id := detachSeq.Add(1)
	done := make(chan result, 1)
	bg := context.WithoutCancel(ctx)
	tasks.Go(bg, "api detach "+key, func(context.Context) {
		res := result{err: upMsg(fmt.Sprintf("task %d was cancelled", id))}
		defer func() {
			if p := recover(); p != nil {
				slog.Error("detached api work panicked", "key", key, "panic", p, "stack", string(debug.Stack()))
				res = result{err: upMsg(panicText(id, p))}
			}
			done <- res
		}()
		out, err := work(bg)
		res = result{out, err}
		racepoint.Hit(bg, pointDetachDone, key)
	})
	select {
	case res := <-done:
		return res.out, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
